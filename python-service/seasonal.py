# Зависимости:
# pip install pandas numpy statsmodels flask

import numpy as np
import pandas as pd
from statsmodels.tsa.seasonal import STL
from flask import Flask, request, jsonify
from typing import Dict, Any

app = Flask(__name__)

# -----------------------------
# Robust MAD
# -----------------------------
def _mad(x: np.ndarray) -> float:
    x = np.asarray(x)
    med = np.nanmedian(x)
    return float(np.nanmedian(np.abs(x - med)))


# -----------------------------
# Основная функция анализа
# -----------------------------
def detect_seasonality_from_json(
    payload: Dict[str, Any],
    step: str = "1h",          # важно: "1h", а не "1H"
    seasonal_period: int = 168,
    min_weeks: int = 4,
    slot_threshold: float = 0.5,
    robust: bool = True,
    trend_mode: str = "ratio",
) -> Dict[str, Any]:
    """
    Вход: payload (dict) с ключами:
      - "timestamps": list of ISO8601 strings (UTC)
      - "values": list of numeric (hourly RPS)
    Возврат: dict:
      - is_seasonal: bool
      - slots_168: list[bool] длины 168
      - trend_factor: float
      - slot_confidence: list[float]
      - global_confidence: float
      - notes: str
    """

    # --- Валидация входа ---
    if not isinstance(payload, dict):
        return {
            "is_seasonal": False,
            "slots_168": [False] * seasonal_period,
            "trend_factor": 1.0,
            "slot_confidence": [0.0] * seasonal_period,
            "global_confidence": 0.0,
            "notes": "payload must be a dict",
        }

    ts = payload.get("timestamps")
    vals = payload.get("values")

    if ts is None or vals is None:
        return {
            "is_seasonal": False,
            "slots_168": [False] * seasonal_period,
            "trend_factor": 1.0,
            "slot_confidence": [0.0] * seasonal_period,
            "global_confidence": 0.0,
            "notes": "payload must contain 'timestamps' and 'values'",
        }

    if len(ts) != len(vals):
        return {
            "is_seasonal": False,
            "slots_168": [False] * seasonal_period,
            "trend_factor": 1.0,
            "slot_confidence": [0.0] * seasonal_period,
            "global_confidence": 0.0,
            "notes": "timestamps and values length mismatch",
        }

    # --- Построение Series ---
    try:
        index = pd.to_datetime(ts, utc=True)
        series = pd.Series(vals, index=index).sort_index()
    except Exception as e:
        return {
            "is_seasonal": False,
            "slots_168": [False] * seasonal_period,
            "trend_factor": 1.0,
            "slot_confidence": [0.0] * seasonal_period,
            "global_confidence": 0.0,
            "notes": f"datetime parse error: {e}",
        }

    # --- Ресемплинг ---
    try:
        series_hourly = series.resample(step).mean()
    except Exception as e:
        return {
            "is_seasonal": False,
            "slots_168": [False] * seasonal_period,
            "trend_factor": 1.0,
            "slot_confidence": [0.0] * seasonal_period,
            "global_confidence": 0.0,
            "notes": f"resample failed: {e}",
        }

    series_hourly = series_hourly.dropna()

    required_points = seasonal_period * min_weeks
    if len(series_hourly) < required_points:
        return {
            "is_seasonal": False,
            "slots_168": [False] * seasonal_period,
            "trend_factor": 1.0,
            "slot_confidence": [0.0] * seasonal_period,
            "global_confidence": 0.0,
            "notes": f"insufficient data: need >= {required_points} hourly points, got {len(series_hourly)}",
        }

    # --- STL ---
    try:
        stl = STL(series_hourly, period=seasonal_period, robust=robust)
        res = stl.fit()
    except Exception as e:
        return {
            "is_seasonal": False,
            "slots_168": [False] * seasonal_period,
            "trend_factor": 1.0,
            "slot_confidence": [0.0] * seasonal_period,
            "global_confidence": 0.0,
            "notes": f"STL failed: {e}",
        }

    seasonal = pd.Series(res.seasonal, index=series_hourly.index)
    trend = pd.Series(res.trend, index=series_hourly.index)
    resid = pd.Series(res.resid, index=series_hourly.index)

    # --- Trend factor (считаем всегда, даже если сезонность потом отключим) ---
    trend_factor = 1.0
    try:
        if trend_mode == "ratio":
            t0_val = float(trend.iloc[0])
            tlast_val = float(trend.iloc[-1])
            if np.isfinite(t0_val) and t0_val != 0:
                trend_factor = float(tlast_val / t0_val)
            else:
                x = np.arange(len(trend))
                coef = np.polyfit(x, trend.values, 1)
                slope = coef[0]
                mean_tr = float(np.nanmean(trend.values)) if np.nanmean(trend.values) != 0 else 1.0
                trend_factor = 1.0 + float(slope / mean_tr)
        else:
            x = np.arange(len(trend))
            coef = np.polyfit(x, trend.values, 1)
            slope = coef[0]
            mean_tr = float(np.nanmean(trend.values)) if np.nanmean(trend.values) != 0 else 1.0
            trend_factor = 1.0 + float(slope / mean_tr)
    except Exception:
        trend_factor = 1.0

    trend_factor = float(np.clip(trend_factor, 0.1, 10.0))

    # --- Грубая проверка "силы" сезонности против шума ---
    # "Берём только сезонные данные, если они минимум в 2 раза больше несезонных"
    seasonal_amp = float(np.nanmean(np.abs(seasonal.values)))
    resid_amp = float(np.nanmean(np.abs(resid.values)))
    denom = max(resid_amp, 1e-9)
    ratio = seasonal_amp / denom

    if ratio < 2.0:
        # Сезонность слабее шума -> считаем, что её нет, анализ в Go пойдёт по полному ряду
        return {
            "is_seasonal": False,
            "slots_168": [False] * seasonal_period,
            "trend_factor": trend_factor,
            "slot_confidence": [0.0] * seasonal_period,
            "global_confidence": 0.0,
            "notes": f"seasonality weaker than noise (seasonal_amp/resid_amp={ratio:.2f} < 2.0)",
        }

    # --- Группировка seasonal по 168 слотам (Mon00..Sun23) ---
    slot_vals = {i: [] for i in range(seasonal_period)}
    t0 = seasonal.index[0].floor("D")
    weeks_per_slot = {i: set() for i in range(seasonal_period)}

    for ts_idx, val in seasonal.items():
        slot = ts_idx.weekday() * 24 + ts_idx.hour
        slot_vals[slot].append(float(val))
        week_idx = int((ts_idx.floor("D") - t0).days // 7)
        weeks_per_slot[slot].add(week_idx)

    history_weeks = max(1, int((seasonal.index[-1].floor("D") - t0).days // 7) + 1)

    # --- Оценка шума и метрик слотов ---
    noise_level = _mad(resid.values)
    if noise_level < 1e-9:
        noise_level = 1e-9

    strengths = np.zeros(seasonal_period)
    repeatabilities = np.zeros(seasonal_period)

    for i in range(seasonal_period):
        vals_i = np.asarray(slot_vals[i]) if slot_vals[i] else np.array([])
        med = float(np.nanmedian(vals_i)) if vals_i.size > 0 else 0.0
        strengths[i] = abs(med) / noise_level
        repeatabilities[i] = len(weeks_per_slot[i]) / float(history_weeks)

    # --- Confidence по слотам ---
    s_min, s_max = strengths.min(), strengths.max()
    if s_max - s_min < 1e-12:
        norm_strength = np.zeros_like(strengths)
    else:
        norm_strength = (strengths - s_min) / (s_max - s_min)

    w_strength = 0.7
    w_repeat = 0.3
    slot_confidence = w_strength * norm_strength + w_repeat * repeatabilities

    slots_168_bool = (slot_confidence >= slot_threshold).tolist()
    selected = np.array(slots_168_bool, dtype=bool)
    global_confidence = float(slot_confidence[selected].mean()) if selected.any() else 0.0
    is_seasonal = bool(selected.any())

    # Если после порога по слотам ничего не выбралось — тоже считаем, что сезонности нет
    if not is_seasonal:
        return {
            "is_seasonal": False,
            "slots_168": [False] * seasonal_period,
            "trend_factor": trend_factor,
            "slot_confidence": slot_confidence.tolist(),
            "global_confidence": 0.0,
            "notes": "no strong seasonal slots after thresholding",
        }

    return {
        "is_seasonal": True,
        "slots_168": [bool(x) for x in slots_168_bool],
        "trend_factor": trend_factor,
        "slot_confidence": slot_confidence.tolist(),
        "global_confidence": global_confidence,
        "notes": f"ok, seasonal_amp/resid_amp={ratio:.2f}",
    }


# -----------------------------
# Flask endpoint
# -----------------------------
@app.route("/analyze", methods=["POST"])
def analyze():
    """
    Ожидает JSON:
    {
      "timestamps": ["2026-04-01T00:00:00Z", ...],
      "values": [12.3, 11.8, ...]
    }
    """
    payload = request.get_json(force=True)
    result = detect_seasonality_from_json(payload)
    return jsonify(result), 200


# -----------------------------
# Local run
# -----------------------------
if __name__ == "__main__":
    app.run(host="0.0.0.0", port=5000)

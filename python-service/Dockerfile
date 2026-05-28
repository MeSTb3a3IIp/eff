FROM python:3.12-slim

WORKDIR /app

RUN apt-get update && apt-get install -y build-essential gfortran libatlas-base-rev rm -rf /var/lib/apt/lists/*

COPY requirements.txt .

RUN pip install --no-cache-dir -r requirements.txt

COPY seasonal.py .

EXPOSE 5000

CMD ["python","seasonal.py"]
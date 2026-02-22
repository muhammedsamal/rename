# Gemini Image Renamer

Uses Google Gemini AI to analyze images and rename them with descriptive, SEO-friendly filenames.

## Setup

1. Clone the repo:
   ```bash
   git clone https://github.com/muhammedsamal/gemini-image-analysis.git
   cd gemini-image-analysis
   ```

2. Set your API key ([get one here](https://makersuite.google.com/app/apikey)):
   ```bash
   export GEMINI_API_KEY='your-api-key-here'
   ```

## Usage

Set the folder path in the script and run:
```bash
uv run gemini-image-analysis.py
```

**Supported formats:** `.jpg`, `.jpeg`, `.png`, `.webp`

## Troubleshooting

| Error | Fix |
|-------|-----|
| `PermissionDenied` | Check API key and Gemini API access |
| `FileNotFoundError` | Verify folder path and permissions |
| `ResourceExhausted` | Hit rate limit — wait or upgrade tier |

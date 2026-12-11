// Generate real 1×1 images; Dispatch classifies uploads by their bytes.
// uv run --with pillow==11.3.0 --no-project python -c 'from base64 import b64encode; from io import BytesIO; from PIL import Image; exec("for name, kind, color in [(\"PNG_RED\", \"PNG\", \"red\"), (\"PNG_BLUE\", \"PNG\", \"blue\"), (\"JPEG\", \"JPEG\", \"green\"), (\"GIF\", \"GIF\", \"yellow\"), (\"WEBP\", \"WEBP\", \"purple\")]:\n    out = BytesIO()\n    Image.new(\"RGB\", (1, 1), color).save(out, kind, optimize=True)\n    print(name, b64encode(out.getvalue()).decode())")'
export const PNG_RED =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR42mP4z8AAAAMBAQD3A0FDAAAAAElFTkSuQmCC";
export const PNG_BLUE =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR42mNgYPgPAAEDAQA2dBFAAAAAAElFTkSuQmCC";
export const JPEG =
  "/9j/4AAQSkZJRgABAQAAAQABAAD/2wBDAAgGBgcGBQgHBwcJCQgKDBQNDAsLDBkSEw8UHRofHh0aHBwgJC4nICIsIxwcKDcpLDAxNDQ0Hyc5PTgyPC4zNDL/2wBDAQkJCQwLDBgNDRgyIRwhMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjL/wAARCAABAAEDASIAAhEBAxEB/8QAFQABAQAAAAAAAAAAAAAAAAAAAAb/xAAUEAEAAAAAAAAAAAAAAAAAAAAA/8QAFAEBAAAAAAAAAAAAAAAAAAAABv/EABQRAQAAAAAAAAAAAAAAAAAAAAD/2gAMAwEAAhEDEQA/AIoAaD3/2Q==";
export const GIF = "R0lGODdhAQABAIEAAP//AAAAAAAAAAAAACwAAAAAAQABAAAIBAABBAQAOw==";
export const WEBP =
  "UklGRjoAAABXRUJQVlA4IC4AAADQAQCdASoBAAEAAUAmJaACdLoB+AADsAD++LUX/zNDPJR5cP/SbPE2eJs+AAAA";

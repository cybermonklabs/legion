import { join } from "node:path";

export function serveAssets(directory: string) {
  const index = Bun.file(join(directory, "index.html"));
  return async (path: string): Promise<Response> => {
    const segments = path.slice(1).split("/");
    if (segments.some((part) => !/^[a-zA-Z0-9_.-]*$/.test(part) || part === "." || part === "..")) {
      return new Response(null, { status: 404 });
    }
    const asset = segments[0] === "assets" || segments.some((part) => part.includes("."));
    const file = asset ? Bun.file(join(directory, ...segments)) : index;
    if (!(await file.exists())) return new Response(null, { status: 404 });
    return new Response(file, {
      headers: {
        "Cache-Control":
          segments[0] === "assets" ? "private, max-age=31536000, immutable" : "no-cache",
        "X-Content-Type-Options": "nosniff",
        "Referrer-Policy": "no-referrer",
      },
    });
  };
}

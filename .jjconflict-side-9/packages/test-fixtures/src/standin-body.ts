export type StandinBody =
  | { readonly body: Record<string, unknown>; readonly refusal?: undefined }
  | { readonly body?: undefined; readonly refusal: Response };

export async function readStandinBody(request: Request): Promise<StandinBody> {
  if (request.method !== "POST") return { body: {} };
  let text: string;
  try {
    text = await request.text();
  } catch (error) {
    return refuse(request, `its body could not be read (${String(error)})`);
  }
  if (text === "") return { body: {} };
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch {
    const type = request.headers.get("content-type") ?? "no content-type";
    return refuse(request, `its body is not JSON (${type}, ${text.length} characters)`);
  }
  if (!isJsonObject(parsed)) return refuse(request, "its body is JSON but not an object");
  return { body: parsed };
}

function isJsonObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function refuse(
  request: Request,
  why: string
): Extract<StandinBody, { readonly refusal: Response }> {
  const url = new URL(request.url);
  const error = `the stand-in at ${url.origin} refused ${request.method} ${url.pathname}: ${why}`;
  console.error(error);
  return { refusal: Response.json({ error }, { status: 400 }) };
}

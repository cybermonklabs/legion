export const BROKER_TOKEN_NOT_ACTIVE = "BROKER_TOKEN_NOT_ACTIVE";

export function isJson(response: Response): boolean {
  const [type = ""] = (response.headers.get("content-type") ?? "").split(";");
  const mediaType = type.trim().toLowerCase();
  return (
    mediaType === "application/json" ||
    (mediaType.length > "+json".length && mediaType.endsWith("+json"))
  );
}

export function firstDuplicateJsonKey(text: string): string | undefined {
  const objects: Set<string>[] = [];
  const member = /[ \t\r\n]*:/y;
  for (let at = 0; at < text.length; at++) {
    const token = text[at];
    if (token === "{") {
      objects.push(new Set());
    } else if (token === "}") {
      objects.pop();
    } else if (token === '"') {
      const start = at++;
      while (at < text.length && text[at] !== '"') {
        at += text[at] === "\\" ? 2 : 1;
      }
      const keys = objects.at(-1);
      member.lastIndex = at + 1;
      if (keys === undefined || !member.test(text)) continue;
      const key: string = JSON.parse(text.slice(start, at + 1));
      if (keys.has(key)) return key;
      keys.add(key);
    }
  }
  return undefined;
}

export async function tokenNotLive(response: Response): Promise<boolean> {
  if (response.status !== 401 || !isJson(response)) return false;
  const text = await response
    .clone()
    .text()
    .catch(() => "");
  let answer: unknown;
  try {
    answer = JSON.parse(text);
  } catch {
    return false;
  }
  return (
    typeof answer === "object" &&
    answer !== null &&
    "code" in answer &&
    answer.code === BROKER_TOKEN_NOT_ACTIVE &&
    firstDuplicateJsonKey(text) === undefined
  );
}

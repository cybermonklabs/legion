import { firstDuplicateJsonKey, isJson } from "./json-answer";

export const BROKER_TOKEN_NOT_ACTIVE = "BROKER_TOKEN_NOT_ACTIVE";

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

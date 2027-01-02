import { ISSUE_KEY_PATTERN } from "./dispatch-block-ref";

const UUID = "[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}";
const ASK_ADDRESS = new RegExp(`^dispatch://${ISSUE_KEY_PATTERN.source.slice(1, -1)}/ask/${UUID}$`);

export function underAsk(under: string): boolean {
  return ASK_ADDRESS.test(under);
}

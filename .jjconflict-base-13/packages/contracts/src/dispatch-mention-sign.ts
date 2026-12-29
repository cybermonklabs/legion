export const MENTION_SIGN = "@";

export function mentionName(name: string): string {
  return `${MENTION_SIGN}${name}`;
}

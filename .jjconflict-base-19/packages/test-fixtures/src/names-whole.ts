export function namesWhole(text: string, name: string): boolean {
  const escaped = name.replace(/[.*+?^${}()|[\]\\]/gu, "\\$&");
  const start = /^\w/u.test(name) ? "(?<![\\w-])" : "";
  const end = /\w$/u.test(name) ? "(?![\\w-])" : "";
  return new RegExp(`${start}${escaped}${end}`, "u").test(text);
}

export function namesMissing(text: string, names: readonly string[]): string[] {
  return names.filter((name) => !namesWhole(text, name));
}

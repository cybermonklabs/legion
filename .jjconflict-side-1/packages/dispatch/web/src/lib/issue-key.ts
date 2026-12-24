export function issueProject(key: string): string {
  return key.split("-")[0] ?? key;
}

export function issueNumber(key: string): string {
  const hyphen = key.indexOf("-");
  return hyphen === -1 ? "" : key.slice(hyphen + 1);
}

const ROLE_END = /\s*(?:·|\(|\[|—|–|\s-\s|:)/u;

export function agentRoleWord(name: string): string {
  const title = name.trim();
  if (/^Legion daemon\b/u.test(title)) return title;
  const role =
    title
      .replace(/^Legion\s+/u, "")
      .split(ROLE_END)[0]
      ?.trim() ?? "";
  return role === "" ? title : role;
}

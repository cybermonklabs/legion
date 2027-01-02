const GITHUB_ISSUE_URL = /^https:\/\/github\.com\/([^/]+\/[^/]+)\/issues\/[0-9]+$/;

export function repoLabelKey(label: string): string {
  return Array.from(label, (char) => (char === "\u0130" ? "i" : char.toLowerCase())).join("");
}

export function ownRepoLabel(
  labels: readonly string[],
  links: readonly { readonly url: string }[]
): string | undefined {
  const linked = new Set(
    links.flatMap(({ url }) => {
      const repo = GITHUB_ISSUE_URL.exec(url)?.[1];
      return repo === undefined ? [] : [repoLabelKey(`repo:${repo}`)];
    })
  );
  return labels.map(repoLabelKey).find((key) => linked.has(key));
}

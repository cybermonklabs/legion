import { type Selection, selectionParams } from "../../../../shared/contract";

export type ChangeLink = {
  repository: string;
  changeKind: "merge" | "deploy";
  changeAt: string;
  number?: number;
  revision?: string;
  destination?: string;
};

export function changeEffectHref(selection: Selection, change: ChangeLink): string {
  const params = selectionParams(selection);
  params.set("repository", change.repository);
  params.set("changeKind", change.changeKind);
  params.set("changeAt", change.changeAt);
  if (change.number !== undefined) params.set("number", String(change.number));
  if (change.revision) params.set("revision", change.revision);
  if (change.destination) params.set("destination", change.destination);
  return `/change-effect?${params}`;
}

const pullPath = /^\/([A-Za-z0-9-]+)\/([A-Za-z0-9_.-]+)\/pull\/([1-9][0-9]*)\/?$/;

export function mergedPullChange(event: {
  kind: string;
  href: string | null;
  at: string;
}): ChangeLink | null {
  if (event.kind !== "pull.merged" || !event.href || !URL.canParse(event.href)) return null;
  const url = new URL(event.href);
  if (url.origin !== "https://github.com" || url.username || url.password) return null;
  const [, owner, repo, number] = pullPath.exec(url.pathname) ?? [];
  if (!owner || !repo || !number || !Number.isSafeInteger(Number(number))) return null;
  return {
    repository: `${owner}/${repo}`,
    changeKind: "merge",
    changeAt: event.at,
    number: Number(number),
  };
}

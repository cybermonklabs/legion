import type { MergeKind } from "./contract";

const proofKinds: Readonly<Record<string, true>> = {
  theorem: true,
  lemma: true,
  Theorem: true,
  Lemma: true,
  Fact: true,
  Remark: true,
  Corollary: true,
  Proposition: true,
  Property: true,
};

type DeclarationEvidence =
  | "declarations_complete"
  | "declarations_incomplete"
  | "no_lean_or_rocq_file";

export const declarationConflictComparison = JSON.stringify(["disagree", null]);

export const isProofDeclaration = ({ kind }: { kind: string }) => Object.hasOwn(proofKinds, kind);

export function isDeclarationEvidence(evidence: string): evidence is DeclarationEvidence {
  return (
    evidence === "declarations_complete" ||
    evidence === "declarations_incomplete" ||
    evidence === "no_lean_or_rocq_file"
  );
}

export const hasComparedFileList = (evidence: string, fileCount: number) =>
  fileCount > 0 || evidence === "no_lean_or_rocq_file";

export type DeclarationGap =
  | "comparison_unavailable"
  | "count"
  | "declarations"
  | "name"
  | "files"
  | "fit";
export type DeclarationVerdict = { kind: MergeKind; gap: DeclarationGap | null };

interface FileChange {
  status: string;
  oldPath: string | null;
  newPath: string | null;
  before: number | null;
  after: number | null;
}

interface DeclarationFile {
  status: string;
  old_path: string;
  new_path: string;
  before_count: number | null;
  after_count: number | null;
  complete: number;
  declarations?:
    | readonly { side: string; kind: string; name: string | null; count: number | null }[]
    | null;
}

function fileChangeFits({ status, oldPath, newPath, before, after }: FileChange) {
  switch (status) {
    case "added":
      return oldPath === null && before === null && newPath !== null;
    case "removed":
    case "deleted":
      return newPath === null && after === null && oldPath !== null;
    case "renamed":
    case "copied":
      return oldPath !== null && newPath !== null;
    case "modified":
    case "changed":
      return oldPath !== null && oldPath === newPath;
    case "unchanged":
      return (
        oldPath !== null &&
        oldPath === newPath &&
        (before === null || after === null || before === after)
      );
    default:
      return false;
  }
}

function lastNamePart(name: string) {
  let escaped = false;
  let start = 0;
  for (let index = 0; index < name.length; index++) {
    const character = name[index];
    if (character === "«") escaped = true;
    else if (character === "»") escaped = false;
    else if (character === "." && !escaped) start = index + 1;
  }
  return name.slice(start);
}

const countablePath = (path: string) => path.endsWith(".lean") || path.endsWith(".v");

export function classifyDeclarations(
  evidence: DeclarationEvidence,
  files: readonly DeclarationFile[]
): DeclarationVerdict {
  const counts = new Map<string, { before?: number; after?: number }>();
  for (const file of files) {
    const { status, old_path, new_path, before_count: before, after_count: after } = file;
    const readsBefore = countablePath(old_path);
    const readsAfter = countablePath(new_path);
    if (
      !fileChangeFits({
        status,
        oldPath: old_path || null,
        newPath: new_path || null,
        before,
        after,
      }) ||
      (!readsBefore && !readsAfter)
    )
      return { kind: "unknown", gap: "fit" };
    const remaining = { before: readsBefore ? before : null, after: readsAfter ? after : null };
    for (const declaration of file.declarations ?? []) {
      const { side, count } = declaration;
      if (side !== "before" && side !== "after") return { kind: "unknown", gap: "fit" };
      if (count === null) return { kind: "unknown", gap: "count" };
      const available = remaining[side];
      if (available === null || count > available) return { kind: "unknown", gap: "fit" };
      remaining[side] = available - count;
      if (isProofDeclaration(declaration)) {
        const name = declaration.name ?? "";
        const totals = counts.get(name) ?? {};
        totals[side] = (totals[side] ?? 0) + count;
        counts.set(name, totals);
      }
    }
    if (file.complete === 0 || (readsBefore && before === null) || (readsAfter && after === null))
      return { kind: "unknown", gap: "count" };
  }
  if (files.some((file) => file.declarations == null))
    return { kind: "unknown", gap: "declarations" };
  if (evidence === "no_lean_or_rocq_file")
    return files.length === 0 ? { kind: "other", gap: null } : { kind: "unknown", gap: "fit" };
  if (evidence === "declarations_incomplete")
    return { kind: "unknown", gap: files.length === 0 ? "comparison_unavailable" : "files" };
  if (files.length === 0) return { kind: "unknown", gap: "fit" };

  if (counts.has("")) return { kind: "unknown", gap: "name" };
  const moved = new Map<
    string,
    { before?: number; after?: number; deleted: number; addedWithoutPlaceholders: number }
  >();
  for (const [name, { before, after }] of counts) {
    if (before !== undefined && after !== undefined) {
      if (after < before) return { kind: "proof", gap: null };
      continue;
    }
    const lastName = lastNamePart(name);
    const group = moved.get(lastName) ?? { deleted: 0, addedWithoutPlaceholders: 0 };
    if (before !== undefined) {
      group.before = (group.before ?? 0) + before;
      group.deleted++;
    }
    if (after !== undefined) {
      group.after = (group.after ?? 0) + after;
      if (after === 0) group.addedWithoutPlaceholders++;
    }
    moved.set(lastName, group);
  }
  for (const { before, after, deleted, addedWithoutPlaceholders } of moved.values()) {
    if (
      after !== undefined &&
      ((before !== undefined && after < before) || addedWithoutPlaceholders > deleted)
    )
      return { kind: "proof", gap: null };
  }
  return { kind: counts.size > 0 ? "proofChange" : "other", gap: null };
}

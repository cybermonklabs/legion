import type { Artifact } from "@legion/contracts";
import type { Owner } from "./dispatch-owner";

type NamedDocument = Pick<Artifact, "slug" | "name"> & { readonly kind?: string };

const DOCUMENT_HINTS_MAX = 8;

function documentHints(documents: readonly NamedDocument[]): string {
  const hints = documents
    .slice(0, DOCUMENT_HINTS_MAX)
    .map((document) => `${document.slug} (${document.name})`);
  return hints.length === 0 ? "none" : hints.join(", ");
}

export function ambiguousDocumentProblem(
  reference: string,
  documents: readonly NamedDocument[],
  scope: string
): string {
  return `"${reference}" names ${documents.length} documents on this ${scope}; use a slug: ${documentHints(documents)}`;
}

export function missingDocumentProblem(
  reference: string,
  documents: readonly NamedDocument[],
  owner: Owner
): string {
  const missing = `document "${reference}" not found by slug; this ${owner.kind}'s`;
  if (documents.length <= DOCUMENT_HINTS_MAX) {
    return `${missing} documents: ${documentHints(documents)}`;
  }
  const read =
    owner.kind === "issue"
      ? `dispatch read --issue ${owner.issue}`
      : `dispatch read --project ${owner.project}`;
  const counted = documents.every((document) => (document.kind ?? "doc") === "doc")
    ? "documents"
    : "documents and files";
  return `${missing} ${documents.length} ${counted} include: ${documentHints(documentsNearest(reference, documents))}; ${read} lists them all`;
}

function documentsNearest<T extends Pick<Artifact, "slug" | "name">>(
  reference: string,
  documents: readonly T[]
): T[] {
  return documents
    .map((document, index) => ({
      document,
      index,
      ...documentCloseness(reference, document.slug, document.name),
    }))
    .sort((a, b) => {
      if (a.near !== b.near) return a.near ? -1 : 1;
      if (a.near && a.distance !== b.distance) return a.distance - b.distance;
      return b.index - a.index;
    })
    .map(({ document }) => document);
}

function documentCloseness(
  reference: string,
  slug: string,
  name: string
): { distance: number; near: boolean } {
  const wanted = [...reference.replace(/[A-Z]/g, (letter) => letter.toLowerCase())];
  const limit = Math.max(2, Math.floor(wanted.length / 3));
  let distance = Number.POSITIVE_INFINITY;
  for (const candidate of [slug, name]) {
    const label = [...candidate.replace(/[A-Z]/g, (letter) => letter.toLowerCase())];
    let edits = boundedEditDistance(wanted, label, limit);
    if (
      (wanted.length >= 4 && label.join("").includes(wanted.join(""))) ||
      (label.length >= 4 && wanted.join("").includes(label.join("")))
    ) {
      edits = Math.abs(label.length - wanted.length);
    } else if (edits > limit) {
      continue;
    }
    distance = Math.min(distance, edits);
  }
  return distance === Number.POSITIVE_INFINITY
    ? { distance: limit + 1, near: false }
    : { distance, near: true };
}

function boundedEditDistance(a: readonly string[], b: readonly string[], limit: number): number {
  if (Math.abs(a.length - b.length) > limit) return limit + 1;
  let previous = Array.from({ length: b.length + 1 }, (_, j) => j);
  let current = new Array<number>(b.length + 1).fill(0);
  for (let i = 1; i <= a.length; i++) {
    current[0] = i;
    let smallest = i;
    for (let j = 1; j <= b.length; j++) {
      const substitution = (previous[j - 1] as number) + (a[i - 1] === b[j - 1] ? 0 : 1);
      current[j] = Math.min(
        (previous[j] as number) + 1,
        (current[j - 1] as number) + 1,
        substitution
      );
      smallest = Math.min(smallest, current[j] as number);
    }
    if (smallest > limit) return limit + 1;
    [previous, current] = [current, previous];
  }
  return Math.min(previous[b.length] as number, limit + 1);
}

import type { Artifact, ArtifactBlock } from "@legion/contracts";
import { commandLine } from "../dispatch-command";
import {
  type AsOfRead,
  type DispatchClient,
  DispatchServiceError,
  DispatchUnreachableError,
  type DocumentArtifact,
  type DocumentRead,
} from "../dispatch-http";
import {
  dispatchDocumentRef,
  dispatchIssueRef,
  type Owner,
  type ParsedDispatchRef,
} from "../dispatch-owner";
import { pathNamesNothingPattern } from "../go-space";
import { ToolInputError } from "../tool-input-errors";
import { orLeftOut, type Reading } from "./as-of";
import { ownerConflictProblems, refForOwner, resolveOwnerArguments } from "./check";
import {
  asObject,
  type DispatchCallCheckInput,
  type OwnerResolution,
  optionalNumber,
  optionalString,
  type ResolvedArtifact,
  type ResolvedIssueDocument,
  stringArg,
  type ToolArguments,
  type VerifiedDocumentId,
} from "./context";
import { DocumentNotFoundError, dispatchAnswered } from "./failures";
import { itemReplyTo, normalizeUUID } from "./refs";
import { newestVersion, versionsOf } from "./uploaded-file";

function documentIdNotFound(reference: string, owner: Owner): DocumentNotFoundError {
  return new DocumentNotFoundError(
    `document with ID "${reference}" not found on this ${owner.kind}`
  );
}

export function listWithDeleted(
  client: DispatchClient,
  owner: Owner,
  read: AsOfRead = {},
  reference?: string
): Promise<readonly DocumentArtifact[]> {
  const withDeleted = { includeDeleted: true };
  return owner.kind === "project"
    ? read.asOf === undefined
      ? client.listProjectDocuments(owner.project, { ...withDeleted, reference })
      : client.listProjectArtifacts(owner.project, true, read, withDeleted)
    : client.listIssueArtifacts(owner.issue, read, withDeleted);
}

interface FoundDocument {
  readonly artifact: DocumentArtifact;
  readonly retired: boolean;
}

function listedDocument(artifact: DocumentArtifact): FoundDocument {
  return { artifact, retired: false };
}

async function readOneDocument(
  answer: (read: DocumentRead) => Promise<Artifact>,
  read: AsOfRead,
  lookup: "exact-id" | "named"
): Promise<FoundDocument | undefined> {
  let retired = false;
  const documentRead: DocumentRead = {
    asOf: read.asOf,
    answeredAt: (cut) => read.answeredAt?.(cut),
    absent: (pointers) => read.absent?.(pointers),
    retired: () => {
      retired = true;
    },
  };
  let artifact: Artifact;
  try {
    artifact = await answer(documentRead);
  } catch (error) {
    if (dispatchAnswered(error, 404)) return undefined;
    if (
      lookup === "named" &&
      (dispatchAnswered(error, 410) ||
        (dispatchAnswered(error, 400) && error.code === "ARTIFACT_REFERENCE_AMBIGUOUS"))
    ) {
      return undefined;
    }
    throw error;
  }
  return { artifact, retired };
}

async function documentByWholeId(
  client: DispatchClient,
  id: string,
  read: AsOfRead,
  owns: (artifact: Pick<Artifact, "issue_key" | "project">) => boolean
): Promise<FoundDocument | undefined> {
  const found = await readOneDocument((opts) => client.getArtifact(id, opts), read, "exact-id");
  return found?.artifact.id === id && owns(found.artifact) ? found : undefined;
}

type IssueOwner = Extract<Owner, { kind: "issue" }>;

function verifyIssueDocument(
  owner: IssueOwner,
  found: { readonly artifact: DocumentArtifact }
): asserts found is Pick<ResolvedIssueDocument, "artifact"> {
  const { id, issue_key: issue } = found.artifact;
  if (typeof id !== "string" || id === "" || (issue !== undefined && issue !== owner.issue)) {
    throw documentIdNotFound(id, owner);
  }
}

export async function issueDocumentById(
  client: DispatchClient,
  reference: string
): Promise<{ readonly owner: IssueOwner; readonly liveId?: VerifiedDocumentId } | null> {
  const id = normalizeUUID(reference);
  const found = id === undefined ? undefined : await documentByWholeId(client, id, {}, () => true);
  if (found === undefined) {
    throw new DocumentNotFoundError(`document with ID "${reference}" not found`);
  }
  const issue = found.artifact.issue_key;
  if (typeof issue !== "string" || issue === "") return null;
  const owner: IssueOwner = { kind: "issue", issue };
  verifyIssueDocument(owner, found);
  if (found.retired || found.artifact.deleted_at !== undefined) return { owner };
  return { owner, liveId: found.artifact.id };
}

function resolvedDocument(
  owner: Owner,
  found: FoundDocument,
  issue?: ResolvedArtifact["issue"]
): ResolvedArtifact {
  return {
    owner,
    ...(issue === undefined ? {} : { issue }),
    artifact: found.artifact,
    ...(found.retired ? { retired: true as const } : {}),
  };
}

interface SelectionPolicy {
  readonly read?: AsOfRead;
  readonly deleted?: boolean;
  readonly preferLiveNames?: boolean;
  readonly retired?: boolean;
  readonly uploadName?: "create" | "replace";
}

interface DocumentSelector {
  readonly label: string;
  readonly kind: "bare" | "slug" | "spec" | "name";
  readonly reference: string;
}

interface DocumentCandidate {
  readonly found: FoundDocument;
  readonly deletion?: unknown;
}

class PartialDocumentSelectionError extends DocumentNotFoundError {}
class AmbiguousDocumentSelectionError extends Error {}

function ownerName(owner: Owner): string {
  return owner.kind === "issue" ? owner.issue : owner.project;
}

function sameOwner(a: Owner, b: Owner): boolean {
  return a.kind === b.kind && ownerName(a) === ownerName(b);
}

function ownerConflict(
  tool: string,
  args: ToolArguments,
  owner: Owner | null,
  reference: ParsedDispatchRef | null,
  refText: string | undefined
): void {
  if (
    owner === null ||
    reference === null ||
    refText === undefined ||
    sameOwner(owner, reference.owner)
  )
    return;
  const given = optionalString(args, owner.kind);
  if (given === undefined) return;
  throw new ToolInputError(tool, [
    `${owner.kind} ${given} and ref ${refText} name two owners; --ref ${refText} alone acts on ${ownerName(reference.owner)}, and --${owner.kind} ${given} alone acts on ${ownerName(owner)}`,
  ]);
}

function soleMatch(
  candidates: readonly DocumentArtifact[],
  selector: DocumentSelector,
  owner: Owner
): DocumentArtifact | undefined {
  const first = candidates[0];
  if (candidates.length > 1) {
    const names = candidates.map(({ id, name }) => `${name} (${id})`).join(", ");
    const links = candidates
      .map(({ slug }) => dispatchDocumentRef(ownerName(owner), slug))
      .join(", ");
    const remedy =
      selector.kind === "name"
        ? "To replace an existing document, pass --force with its full ID. To create a document, choose a different filename."
        : "Use a full document ID or a dispatch:// document reference.";
    throw new AmbiguousDocumentSelectionError(
      `"${selector.reference}" names ${candidates.length} documents on ${owner.kind} ${ownerName(owner)}: ${names}. ${remedy} Exact links: ${links}`
    );
  }
  return first;
}

function referenceSelector(ref: ParsedDispatchRef, label: string): DocumentSelector | undefined {
  if (
    ref.kind === "spec" ||
    (ref.kind === "block" &&
      ref.owner.kind === "issue" &&
      ref.document === `${dispatchIssueRef(ref.owner.issue)}/spec`)
  ) {
    return { kind: "spec", reference: "spec", label };
  }
  const slug =
    ref.kind === "artifact" || (ref.kind === "block" && ref.item === undefined)
      ? ref.id
      : ref.artifact;
  return slug === undefined ? undefined : { kind: "slug", reference: slug, label };
}

async function resolveDocumentSelection(
  client: DispatchClient,
  owner: Owner,
  selectors: readonly DocumentSelector[],
  {
    read = {},
    deleted = false,
    preferLiveNames = owner.kind === "project" && !deleted,
    retired = false,
    uploadName,
  }: SelectionPolicy = {},
  tool = "dispatch_doc_read"
): Promise<ResolvedArtifact> {
  const issue =
    owner.kind === "issue" && uploadName === undefined
      ? await client.getIssue(owner.issue, read)
      : undefined;
  const listed = issue?.artifacts ?? [];
  const liveProject = owner.kind === "project" && read.asOf === undefined;
  let inventory: Promise<readonly DocumentArtifact[]> | undefined;
  let ordinary: Promise<readonly DocumentArtifact[]> | undefined;
  const filtered = new Map<string, Promise<readonly DocumentArtifact[]>>();
  let afterInventory: Promise<void> = Promise.resolve();
  const all = (reference: string, includeDeleted = true) => {
    if (owner.kind !== "project" || read.asOf !== undefined) {
      inventory ??= listWithDeleted(client, owner, read);
      return inventory;
    }
    const key = `${includeDeleted}:${reference}`;
    const known = filtered.get(key);
    if (known !== undefined) return known;
    const next = afterInventory.then(() =>
      client.listProjectDocuments(owner.project, { reference, includeDeleted })
    );
    filtered.set(key, next);
    afterInventory = next.then(
      () => undefined,
      () => undefined
    );
    return next;
  };
  const resolveOne = async (
    selector: DocumentSelector,
    wholeId: string | undefined
  ): Promise<DocumentCandidate> => {
    const { reference, kind } = selector;
    if (kind === "spec" || (kind === "bare" && issue !== undefined && reference === "spec")) {
      const primary = listed.find((row) => row.primary || row.id === issue?.primary_artifact_id);
      if (primary !== undefined) return { found: listedDocument(primary) };
      throw new DocumentNotFoundError(documentReferenceProblem(reference, listed, owner));
    }
    if (wholeId !== undefined) {
      const live = listed.find((row) => row.id === wholeId);
      if (live !== undefined) return { found: listedDocument(live) };
      try {
        const identified = await documentByWholeId(client, wholeId, read, (row) =>
          owner.kind === "issue"
            ? row.issue_key === owner.issue
            : (row.issue_key ?? null) === null && row.project === owner.project
        );
        if (identified !== undefined) return { found: identified };
      } catch (error) {
        if (!dispatchAnswered(error, 410)) throw error;
        const marked = (await all(wholeId)).find((row) => row.id === wholeId);
        if (marked !== undefined) return { found: listedDocument(marked), deletion: error };
      }
      throw documentIdNotFound(wholeId, owner);
    }
    if (kind === "slug") {
      const live = soleMatch(
        listed.filter((row) => row.slug === reference),
        selector,
        owner
      );
      if (live !== undefined) return { found: listedDocument(live) };
    }
    let namedRead: Promise<FoundDocument | undefined> | undefined;
    const named = () => {
      namedRead ??= readOneDocument(
        (opts) =>
          owner.kind === "issue"
            ? client.getIssueArtifact(owner.issue, reference, opts)
            : client.getProjectArtifact(owner.project, reference, opts),
        read,
        "named"
      );
      return namedRead;
    };
    const preferLive = preferLiveNames && uploadName === undefined && kind === "bare";
    const bareSlug = kind === "bare" && /^[a-z0-9-]+$/.test(reference);
    let routed: FoundDocument | undefined;
    let namedFailure: unknown;
    if (kind === "slug") {
      routed = await named();
      if (routed?.artifact.slug === reference) return { found: routed };
    } else if (liveProject && preferLive && !bareSlug && !pathNamesNothingPattern.test(reference)) {
      try {
        routed = await named();
      } catch (error) {
        if (!(error instanceof DispatchServiceError || error instanceof DispatchUnreachableError)) {
          throw error;
        }
        namedFailure = error;
      }
    }
    for (const includeDeleted of preferLive ? [false, true] : [true]) {
      const candidates = await all(reference, includeDeleted);
      const matches = candidates.filter(
        (row) =>
          (includeDeleted || row.deleted_at === undefined) &&
          (row.slug === reference || (kind !== "slug" && row.name === reference))
      );
      if (bareSlug && !candidates.some((row) => row.slug === reference)) {
        routed = await named();
        const row = routed?.artifact;
        if (
          row !== undefined &&
          (includeDeleted || row.deleted_at === undefined) &&
          row.slug === reference &&
          !matches.some((match) => match.id === row.id)
        ) {
          matches.push(row);
        }
      }
      const match = soleMatch(matches, selector, owner);
      if (match !== undefined) {
        return { found: routed?.artifact.id === match.id ? routed : listedDocument(match) };
      }
    }
    if (namedFailure !== undefined) throw namedFailure;
    if (uploadName !== undefined) {
      throw new DocumentNotFoundError(`No document matches "${reference}".`);
    }
    let hints: readonly DocumentArtifact[];
    if (liveProject) {
      ordinary ??= client.listProjectDocuments(owner.project);
      hints = await ordinary;
    } else {
      hints = (await all(reference)).filter((row) => row.deleted_at === undefined);
    }
    throw new DocumentNotFoundError(documentReferenceProblem(reference, hints, owner));
  };

  const [first] = selectors;
  if (first === undefined) throw new DocumentNotFoundError("No document selector was supplied.");
  const target =
    selectors.length === 1
      ? await resolveOne(first, bareDocumentId(first))
      : await agreeOnDocument(selectors, owner, tool, resolveOne);
  const { artifact } = target.found;
  if (!deleted && artifact.deleted_at !== undefined) {
    if (target.deletion !== undefined) throw target.deletion;
    const live = await client.getArtifact(artifact.id, read);
    if (live.id !== artifact.id) throw documentIdNotFound(artifact.id, owner);
    return resolvedDocument(owner, listedDocument(live), issue);
  }
  if (!retired && target.found.retired) {
    throw new Error(
      `Dispatch retired ${artifact.name} (${artifact.id}) on ${ownerName(owner)}. It takes no new writes.`
    );
  }
  return resolvedDocument(owner, target.found, issue);
}

function bareDocumentId({ kind, reference }: DocumentSelector): string | undefined {
  return kind === "bare" ? normalizeUUID(reference) : undefined;
}

async function agreeOnDocument(
  selectors: readonly DocumentSelector[],
  owner: Owner,
  tool: string,
  resolve: (selector: DocumentSelector, wholeId: string | undefined) => Promise<DocumentCandidate>
): Promise<DocumentCandidate> {
  const metadata = new Map<string, Promise<DocumentCandidate>>();
  const results = await Promise.all(
    selectors.map(async (selector) => {
      const id = bareDocumentId(selector);
      const key = `${selector.kind}:${id ?? selector.reference}`;
      let pending = metadata.get(key);
      if (pending === undefined) {
        pending = resolve(selector, id);
        metadata.set(key, pending);
      }
      try {
        return { selector, candidate: await pending };
      } catch (error) {
        if (
          !(
            error instanceof DocumentNotFoundError ||
            error instanceof AmbiguousDocumentSelectionError
          )
        )
          throw error;
        return { selector, error };
      }
    })
  );
  const resolved = results.flatMap(({ candidate }) => (candidate === undefined ? [] : [candidate]));
  const label = () =>
    results
      .map(({ selector, candidate, error }) => {
        if (candidate !== undefined) {
          const { id, name } = candidate.found.artifact;
          return `${selector.label} names ${name} (${id}) on ${ownerName(owner)}`;
        }
        const outcome =
          error instanceof AmbiguousDocumentSelectionError
            ? `is ambiguous: ${error.message}`
            : "names no document";
        return `${selector.label} ${outcome}`;
      })
      .join("; ");
  if (results.some(({ error }) => error instanceof AmbiguousDocumentSelectionError)) {
    throw new ToolInputError(tool, [label()]);
  }
  const [first] = resolved;
  if (first === undefined) throw new DocumentNotFoundError(`Document not found: ${label()}.`);
  if (resolved.length !== results.length) {
    throw new PartialDocumentSelectionError(`Document not found: ${label()}.`);
  }
  if (resolved.some(({ found }) => found.artifact.id !== first.found.artifact.id)) {
    throw new ToolInputError(tool, [`${label()}. Use only one selector.`]);
  }
  return (
    resolved.find(({ found }) => found.artifact.deleted_at !== undefined) ??
    resolved.find(({ found }) => found.retired) ??
    first
  );
}

export function resolveArtifact(
  client: DispatchClient,
  owner: Owner,
  reference: string | undefined,
  { canonical = false, ...policy }: SelectionPolicy & { readonly canonical?: boolean } = {}
): Promise<ResolvedArtifact> {
  if (owner.kind === "project" && reference === undefined) {
    throw new Error("artifact is required for a project document");
  }
  return resolveDocumentSelection(
    client,
    owner,
    [
      {
        kind: canonical ? "slug" : policy.uploadName === "create" ? "name" : "bare",
        reference: reference ?? "spec",
        label: reference ?? "spec",
      },
    ],
    policy
  );
}

export function resolveProjectDocument(
  client: DispatchClient,
  project: string,
  slug: string
): Promise<ResolvedArtifact> {
  return resolveArtifact(client, { kind: "project", project }, slug, {
    canonical: true,
    retired: true,
  });
}

export interface DocumentTargets {
  readonly owner: Owner | null;
  documentOwner(): Owner;
  resolveDocument(owner: Owner, reference: string | undefined): Promise<ResolvedArtifact>;
  readonly hasDocumentSelector: boolean;
  readonly checkDocumentSelectors: (() => Promise<ResolvedArtifact>) | undefined;
}

export async function documentTargets(
  client: DispatchClient,
  resolution: OwnerResolution,
  { tool, args }: Pick<DispatchCallCheckInput, "tool" | "args">,
  reading?: Pick<Reading, "cut">
): Promise<DocumentTargets> {
  const read: AsOfRead = reading?.cut ?? {};
  const ref = refForOwner(tool, args, resolution.ref);
  const owner: Owner | null =
    resolution.owner?.kind === "issue"
      ? { kind: "issue", issue: await resolveExistingIssue(client, resolution.owner.issue, read) }
      : resolution.owner;
  const refText = optionalString(resolution.args, "ref");
  ownerConflict(tool, args, owner, ref, refText);
  const explicit = optionalString(args, "artifact");
  const anchor = tool === "dispatch_ask" ? asObject(args.anchor) : null;
  const anchored = anchor === null ? undefined : optionalString(anchor, "artifact");
  const selectors: DocumentSelector[] = [];
  if (explicit !== undefined) {
    selectors.push({ kind: "bare", reference: explicit, label: `--artifact ${explicit}` });
  }
  if (ref !== null && refText !== undefined) {
    const selected = referenceSelector(ref, `--ref ${refText}`);
    if (selected !== undefined) selectors.push(selected);
  }
  if (anchored !== undefined) {
    selectors.push({ kind: "bare", reference: anchored, label: `anchor.artifact ${anchored}` });
  }
  if (tool === "dispatch_comment") {
    for (const [field, flag] of [
      ["reply_to", "--reply-to"],
      ["reply_to_ask", "--reply-to-ask"],
    ] as const) {
      const reply = itemReplyTo(args, field);
      if (reply?.ref === undefined || owner === null) continue;
      const label = `${flag} ${stringArg(args, field)}`;
      if (!sameOwner(owner, reply.ref.owner)) {
        throw new ToolInputError(tool, [
          `${label} names owner ${ownerName(reply.ref.owner)}, not ${ownerName(owner)}. Use a reply link on the same owner.`,
        ]);
      }
      const selected = referenceSelector(reply.ref, label);
      if (selected !== undefined) selectors.push(selected);
    }
  }
  const retainedReply =
    owner?.kind === "project" &&
    tool === "dispatch_comment" &&
    optionalString(args, "quote") === undefined &&
    (optionalString(args, "reply_to") !== undefined ||
      optionalString(args, "reply_to_ask") !== undefined);
  const policy: SelectionPolicy = {
    read,
    preferLiveNames:
      tool === "dispatch_doc_read" || tool === "dispatch_read" || tool === "dispatch_spec_form",
    retired:
      reading !== undefined ||
      retainedReply ||
      (tool === "dispatch_artifact_rename" && owner?.kind === "project"),
    deleted:
      tool === "dispatch_artifact_delete" ||
      tool === "dispatch_artifact_restore" ||
      (tool === "dispatch_read" &&
        (ref?.kind === "ask" || ref?.kind === "comment" || ref?.item !== undefined)),
  };
  let checked: Promise<ResolvedArtifact> | undefined;
  const selectedDocument = (target: Owner) => {
    if (owner === null || !sameOwner(owner, target)) {
      return Promise.reject(
        new Error(`Document selectors do not name owner ${ownerName(target)}.`)
      );
    }
    checked ??= resolveDocumentSelection(client, owner, selectors, policy, tool);
    return checked;
  };
  const checkDocumentSelectors =
    owner !== null && selectors.length > 1 ? () => selectedDocument(owner) : undefined;
  return {
    owner,
    hasDocumentSelector: selectors.length > 0,
    checkDocumentSelectors,
    documentOwner: () => {
      if (owner === null) throw new Error("issue or project is required");
      return owner;
    },
    resolveDocument: (target, fallback) =>
      selectors.length === 0
        ? resolveArtifact(client, target, fallback, policy)
        : selectedDocument(target),
  };
}

export async function resolveIssueDocument(
  client: DispatchClient,
  issue: string,
  reference: string | ParsedDispatchRef,
  policy: Pick<SelectionPolicy, "retired"> = {}
): Promise<ResolvedIssueDocument> {
  const owner: IssueOwner = { kind: "issue", issue: await resolveExistingIssue(client, issue, {}) };
  let resolved: ResolvedArtifact;
  if (typeof reference === "string") {
    resolved = await resolveArtifact(client, owner, reference, policy);
  } else {
    if (
      !sameOwner(owner, reference.owner) ||
      (reference.kind !== "artifact" && reference.kind !== "spec")
    ) {
      throw new DocumentNotFoundError(
        `the reference does not name a document of issue ${owner.issue}`
      );
    }
    resolved = await resolveDocumentSelection(
      client,
      owner,
      [
        {
          kind: reference.kind === "spec" ? "spec" : "slug",
          reference: reference.id,
          label: reference.id,
        },
      ],
      policy
    );
  }
  verifyIssueDocument(owner, resolved);
  return resolved;
}

export async function resolveIssueDocumentId(
  client: DispatchClient,
  issue: string,
  reference: string | ParsedDispatchRef
): Promise<VerifiedDocumentId> {
  return (await resolveIssueDocument(client, issue, reference)).artifact.id;
}
const documentHintLimit = 8;

function documentReferenceProblem(
  reference: string,
  documents: readonly (Pick<Artifact, "slug" | "name"> & { readonly kind?: Artifact["kind"] })[],
  owner: Owner
): string {
  const scope = owner.kind;
  const busy = documents.length > documentHintLimit;
  const hints = (busy ? documentsNearest(reference, documents) : documents)
    .slice(0, documentHintLimit)
    .map((document) => `${document.slug} (${document.name})`);
  const list = hints.length === 0 ? "none" : hints.join(", ");
  if (busy) {
    const read =
      owner.kind === "issue"
        ? `dispatch read --issue ${owner.issue}`
        : `dispatch read --project ${owner.project}`;
    const counted = documents.every((document) => (document.kind ?? "doc") === "doc")
      ? "documents"
      : "documents and files";
    return `document "${reference}" not found by slug; this ${scope}'s ${documents.length} ${counted} include: ${list}; ${read} lists them all`;
  }
  return `document "${reference}" not found by slug; this ${scope}'s documents: ${list}`;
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

export function documentListLines(
  documents: readonly Pick<Artifact, "slug" | "name" | "kind">[],
  asOf?: string
): string[] {
  return documents.length === 0
    ? ["- none"]
    : documents.map((document) => {
        const kind: Artifact["kind"] | undefined = document.kind;
        return `- ${document.slug} (${document.name}, ${orLeftOut(kind, asOf)})`;
      });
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
export function anchor(
  artifact: Pick<Artifact, "id">,
  args: Record<string, unknown>
): { artifact: string; quote: string; occurrence?: number } | undefined {
  const quote = optionalString(args, "quote");
  if (quote === undefined) return undefined;
  const occurrence = optionalNumber(args, "occurrence");
  return { artifact: artifact.id, quote, ...(occurrence === undefined ? {} : { occurrence }) };
}
export function documentPlaysPlan(
  artifact: Pick<Artifact, "role" | "slug" | "issue_key">
): boolean {
  return (
    artifact.role === "plan" ||
    ((artifact.role ?? "") === "" &&
      typeof artifact.issue_key === "string" &&
      artifact.slug === "plan-md")
  );
}

function reviewContent(hash: string | null | undefined, source: string | null | undefined): string {
  if (hash == null) return "";
  return `, content sha256:${hash}${source === "backfill" ? " (hashed after approval)" : ""}`;
}

function approverName(by: string, kind: string | undefined): string {
  if (kind === "plan_review") return `plan review (${by})`;
  if (kind === "parent_owner") return `parent architect (${by})`;
  return by;
}

export interface VersionApprovalReview {
  readonly state: string;
  readonly actor?: { readonly id?: string | undefined } | undefined;
  readonly kind?: string | undefined;
  readonly created_at: string;
  readonly carries_version?: number | null | undefined;
  readonly reason?: string | null | undefined;
  readonly content_sha256?: string | null | undefined;
  readonly content_sha256_source?: string | null | undefined;
}

export function versionApprovalLine(
  version: number,
  review: VersionApprovalReview | undefined,
  retired: boolean
): string {
  if (review?.state !== "approved" && review?.state !== "changes_requested") {
    return `Approval: v${version} was not approved`;
  }
  const by = review.actor?.id ?? "unknown";
  const content = reviewContent(review.content_sha256, review.content_sha256_source);
  if (review.state === "changes_requested") {
    return `Approval: changes requested on v${version} by ${by} at ${review.created_at}: ${review.reason ?? ""}${content}`;
  }
  const approver = approverName(by, review.kind);
  const retirement = retired ? ", superseded by the document's retirement" : "";
  const origin = review.carries_version;
  const approval = `Approval: approved v${version} by ${approver}`;
  if (origin === undefined) {
    return `${approval}, carry origin unknown (recorded at ${review.created_at})${retirement}${content}`;
  }
  const carry = origin === null ? "" : `, carried from v${origin}`;
  return `${approval}${carry} at ${review.created_at}${retirement}${content}`;
}

export function approvalLine(
  artifact: Pick<Artifact, "approval" | "role" | "slug" | "issue_key">,
  issueClosed: boolean,
  retired = false
): string | undefined {
  const approval = artifact.approval;
  if (approval === undefined || approval.state === "draft") return undefined;
  const content = reviewContent(approval.content_sha256, approval.content_sha256_source);
  const by = approval.by?.id ?? "unknown";
  const approver = approverName(by, approval.kind);
  switch (approval.state) {
    case "awaiting": {
      const turn = approval.waiting_on === undefined ? "" : `, waiting on ${approval.waiting_on}`;
      return `Approval: awaiting${turn} (requested by ${approval.requested_by?.id ?? "unknown"}, ask ${approval.ask_id ?? "?"})`;
    }
    case "approved":
      return `Approval: approved v${approval.version} by ${approver}${content}`;
    case "stale": {
      if (retired) {
        const since =
          approval.version === approval.latest_version
            ? "superseded by the document's retirement"
            : `changed since (now v${approval.latest_version}), and the document is retired`;
        return `Approval: approved v${approval.version} by ${approver}, ${since} - a retired document takes no new text, and no approval of it stands${content}`;
      }
      const changed = `Approval: approved v${approval.version} by ${approver}, changed since (now v${approval.latest_version})`;
      if (issueClosed) {
        return `${changed} - its issue is closed, and Dispatch records no approval of a closed issue's document${content}`;
      }
      if (documentPlaysPlan(artifact)) {
        return `${changed} - a plan review of this version records a new approval with dispatch plan-approve${content}`;
      }
      if (approval.kind === "parent_owner") {
        return `${changed} - the parent architect can approve the new version if it divides approved work and keeps each approved check unchanged${content}`;
      }
      return `${changed} - request approval again once the human has agreed to every point in this version, with a --summary naming what changed since v${approval.version}${content}`;
    }
    case "changes_requested":
      return `Approval: changes requested on v${approval.version} by ${by}: ${approval.reason ?? ""}${content}`;
    default:
      return undefined;
  }
}

export function retiredLine(resolved: ResolvedArtifact): string {
  const { artifact } = resolved;
  const latest = newestVersion(versionsOf(artifact) ?? [])?.number ?? 0;
  const saved =
    latest === 0
      ? ""
      : `; each version it saved stays readable, the latest at ${dispatchDocumentRef(resolved.issue?.key ?? artifact.project, artifact.slug)}@v${latest}`;
  return `Retired: Dispatch retired this document, so no list of this ${resolved.owner.kind}'s documents names it and it takes no new text${saved}.`;
}

export interface LiveBlocks {
  readonly bytes: Uint8Array;
  readonly token: string | undefined;
  readonly deleteCount: number | undefined;
  readonly version: number | null;
  readonly blocks: ArtifactBlock[];
}

export async function liveBlocks(
  client: DispatchClient,
  artifact: Pick<Artifact, "id" | "name">,
  read: AsOfRead = {}
): Promise<LiveBlocks> {
  const text = await client.docReadWithBlocks(artifact.id, read);
  if (text.blocks === undefined) {
    throw new Error(
      `${artifact.name} was read from a Dispatch older than this command: it serves a document's blocks only on their own route, not beside the text they index, so nothing was listed.`
    );
  }
  return {
    bytes: new TextEncoder().encode(text.markdown),
    token: text.token,
    deleteCount: typeof text.delete_count === "number" ? text.delete_count : undefined,
    version: text.version ?? null,
    blocks: text.blocks,
  };
}
export interface DocumentTarget {
  readonly issue?: string;
  readonly project?: string;
  readonly artifact?: string;
  readonly ref?: string;
}

export type DocumentTargetContext = Pick<
  DispatchCallCheckInput,
  "cwd" | "env" | "exec" | "serverUrls"
>;

export interface DocumentBlock {
  readonly id: string | undefined;
  readonly text: string;
}

export interface DocumentBlocks {
  readonly name: string;
  readonly slug: string;
  readonly blocks: DocumentBlock[];
}

export async function readDocumentBlocks(
  client: DispatchClient,
  target: DocumentTarget,
  context: DocumentTargetContext
): Promise<DocumentBlocks | "not-found"> {
  const tool = "dispatch_doc_edit";
  const args: ToolArguments = { ...target };
  const problems: string[] = [];
  const resolution = await resolveOwnerArguments(
    tool,
    args,
    { ...context, whoami: () => client.whoami() },
    problems
  );
  problems.push(
    ...ownerConflictProblems(tool, args, resolution.ref, optionalString(resolution.args, "ref"))
  );
  if (problems.length > 0) throw new ToolInputError(tool, problems);
  const { documentOwner, resolveDocument } = await documentTargets(client, resolution, {
    tool,
    args,
  });
  let resolved: ResolvedArtifact;
  try {
    resolved = await resolveDocument(documentOwner(), stringArg(resolution.args, "artifact"));
  } catch (error) {
    if (
      error instanceof DocumentNotFoundError &&
      !(error instanceof PartialDocumentSelectionError)
    ) {
      return "not-found";
    }
    throw error;
  }
  const live = await liveBlocks(client, resolved.artifact);
  const decoder = new TextDecoder();
  return {
    name: resolved.artifact.name,
    slug: resolved.artifact.slug,
    blocks: live.blocks.map((block) => ({
      id: block.id,
      text: decoder.decode(live.bytes.subarray(block.from, block.to)),
    })),
  };
}
async function resolveExistingIssue(
  client: DispatchClient,
  issueReference: string,
  read: AsOfRead
): Promise<string> {
  try {
    return await client.resolveIssue(issueReference, read);
  } catch (error) {
    if (dispatchAnswered(error, 404)) {
      throw new Error(
        `no Dispatch issue is linked to ${issueReference}; create it first with ` +
          `${commandLine("dispatch_issue", { external: issueReference })} --project <key> --title <title>`
      );
    }
    throw error;
  }
}

export function readRefOwner(
  client: DispatchClient,
  owner: Owner,
  readDocument: () => Promise<unknown>,
  read: AsOfRead = {}
): () => Promise<unknown> {
  return async () => (owner.kind === "issue" ? client.getIssue(owner.issue, read) : readDocument());
}

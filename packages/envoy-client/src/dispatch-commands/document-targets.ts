import type { Artifact, ArtifactBlock } from "@legion/contracts";
import { commandLine } from "../dispatch-command";
import type { AsOfRead, DispatchClient, DocumentRead } from "../dispatch-http";
import { dispatchDocumentRef, type Owner, type ParsedDispatchRef } from "../dispatch-owner";
import { ToolInputError } from "../tool-input-errors";
import { orLeftOut, type Reading } from "./as-of";
import { ownerConflictProblems, refForOwner, resolveOwnerArguments } from "./check";
import {
  type DispatchCallCheckInput,
  type OwnerResolution,
  optionalNumber,
  optionalString,
  type ResolvedArtifact,
  stringArg,
  type ToolArguments,
} from "./context";
import { DocumentNotFoundError, dispatchAnswered } from "./failures";
import { normalizeUUID } from "./refs";
import { newestVersion } from "./uploaded-file";

function documentIdNotFound(reference: string, owner: Owner): DocumentNotFoundError {
  return new DocumentNotFoundError(
    `document with ID "${reference}" not found on this ${owner.kind}`
  );
}

function artifactByReference(
  artifacts: readonly Artifact[],
  artifactReference: string,
  owner: Owner,
  canonical: boolean
): Artifact {
  const bySlug = artifacts.find((candidate) => candidate.slug === artifactReference);
  if (canonical && bySlug !== undefined) return bySlug;
  const byId = artifacts.find((candidate) => candidate.id === artifactReference);
  if (byId !== undefined) return byId;
  if (!canonical && normalizeUUID(artifactReference) === artifactReference) {
    throw documentIdNotFound(artifactReference, owner);
  }
  if (bySlug !== undefined) return bySlug;
  const byName = artifacts.filter((candidate) => candidate.name === artifactReference);
  if (byName.length > 1) {
    throw new Error(documentReferenceProblem(artifactReference, byName, owner, true));
  }
  const [artifact] = byName;
  if (artifact === undefined) {
    throw new DocumentNotFoundError(documentReferenceProblem(artifactReference, artifacts, owner));
  }
  return artifact;
}

async function liveOrDeletedByReference(
  client: DispatchClient,
  artifacts: readonly Artifact[],
  reference: string,
  owner: Owner,
  { canonical, deleted, read }: { canonical: boolean; deleted: boolean; read: AsOfRead },
  withDeleted: () => Promise<readonly Artifact[]>
): Promise<Artifact> {
  try {
    return artifactByReference(artifacts, reference, owner, canonical);
  } catch (error) {
    if (!(error instanceof DocumentNotFoundError)) throw error;
    let listed: readonly Artifact[];
    try {
      listed = await withDeleted();
    } catch (failed) {
      throw deleted ? failed : error;
    }
    let found: Artifact;
    try {
      found = artifactByReference(listed, reference, owner, canonical);
    } catch (unfound) {
      throw unfound instanceof DocumentNotFoundError ? error : unfound;
    }
    return deleted || found.deleted_at === undefined ? found : client.getArtifact(found.id, read);
  }
}

export function listWithDeleted(
  client: DispatchClient,
  owner: Owner,
  read: AsOfRead = {}
): Promise<readonly Artifact[]> {
  const withDeleted = { includeDeleted: true };
  return owner.kind === "project"
    ? client.listProjectArtifacts(owner.project, true, read, withDeleted)
    : client.listIssueArtifacts(owner.issue, read, withDeleted);
}

interface FoundDocument {
  readonly artifact: Artifact;
  readonly retired: boolean;
}

function listedDocument(artifact: Artifact): FoundDocument {
  return { artifact, retired: false };
}

async function readOneDocument(
  answer: (read: DocumentRead) => Promise<Artifact>,
  read: AsOfRead,
  ambiguousIsNone = false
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
      ambiguousIsNone &&
      dispatchAnswered(error, 400) &&
      error.code === "ARTIFACT_REFERENCE_AMBIGUOUS"
    ) {
      return undefined;
    }
    throw error;
  }
  return { artifact, retired };
}

async function documentByWholeId(
  client: DispatchClient,
  reference: string,
  read: AsOfRead,
  owns: (artifact: Artifact) => boolean
): Promise<FoundDocument | undefined> {
  if (normalizeUUID(reference) !== reference) return undefined;
  const found = await readOneDocument(
    (documentRead) => client.getArtifact(reference, documentRead),
    read
  );
  return found !== undefined && owns(found.artifact) ? found : undefined;
}

async function issueDocumentToRead(
  client: DispatchClient,
  issueKey: string,
  listed: readonly Artifact[],
  reference: string,
  canonical: boolean,
  read: AsOfRead
): Promise<FoundDocument> {
  const owner: Owner = { kind: "issue", issue: issueKey };
  const byListedSlug = listed.find((candidate) => candidate.slug === reference);
  const byListedId = listed.find((candidate) => candidate.id === reference);
  const bySlug = async (): Promise<FoundDocument | undefined> => {
    const found = await readOneDocument(
      (documentRead) => client.getIssueArtifact(issueKey, reference, documentRead),
      read,
      true
    );
    return found?.artifact.slug === reference ? found : undefined;
  };
  if (canonical) {
    if (byListedSlug !== undefined) return listedDocument(byListedSlug);
    const slugged = await bySlug();
    if (slugged !== undefined) return slugged;
  }
  if (byListedId !== undefined) return listedDocument(byListedId);
  const identified = await documentByWholeId(
    client,
    reference,
    read,
    (artifact) => artifact.issue_key === issueKey
  );
  if (identified !== undefined) return identified;
  try {
    return listedDocument(artifactByReference(listed, reference, owner, canonical));
  } catch (error) {
    if (
      canonical ||
      normalizeUUID(reference) === reference ||
      !(error instanceof DocumentNotFoundError)
    ) {
      throw error;
    }
    const slugged = await bySlug();
    if (slugged === undefined) throw error;
    return slugged;
  }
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

function routeSettlesBareReference(routed: Artifact, reference: string): boolean {
  return (
    routed.id === reference || (routed.slug === reference && normalizeUUID(reference) === undefined)
  );
}

export async function resolveArtifact(
  client: DispatchClient,
  owner: Owner,
  reference: string | undefined,
  {
    canonical = false,
    read = {},
    deleted = false,
    retired = false,
  }: {
    readonly canonical?: boolean;
    readonly read?: AsOfRead;
    readonly deleted?: boolean;
    readonly retired?: boolean;
  } = {}
): Promise<ResolvedArtifact> {
  const bareId = canonical || reference === undefined ? undefined : normalizeUUID(reference);
  const artifactReference = bareId ?? reference;
  if (owner.kind === "project") {
    if (artifactReference === undefined) {
      throw new Error("artifact is required for a project document");
    }
    if (bareId !== undefined) {
      const found = await documentByWholeId(
        client,
        bareId,
        read,
        (artifact) => (artifact.issue_key ?? null) === null && artifact.project === owner.project
      ).catch(async (error: unknown) => {
        if (!dispatchAnswered(error, 410)) throw error;
        const listed = await listWithDeleted(client, owner, read);
        const exact = artifactByReference(listed, bareId, owner, false);
        if (!deleted && exact.deleted_at !== undefined) throw error;
        return listedDocument(exact);
      });
      if (found === undefined || (found.retired && !retired)) {
        throw documentIdNotFound(bareId, owner);
      }
      return resolvedDocument(owner, found);
    }
    const routed = await readOneDocument(
      (documentRead) => client.getProjectArtifact(owner.project, artifactReference, documentRead),
      read
    ).catch((error: unknown) => {
      if (deleted && dispatchAnswered(error, 410)) return undefined;
      throw error;
    });
    if (
      routed !== undefined &&
      (canonical || routeSettlesBareReference(routed.artifact, artifactReference))
    ) {
      return resolvedDocument(owner, routed);
    }
    const unlinked = await client.listProjectArtifacts(owner.project, true, read);
    const artifacts =
      routed === undefined
        ? unlinked
        : [routed.artifact, ...unlinked.filter((candidate) => candidate.id !== routed.artifact.id)];
    const checkedWholeId =
      retired &&
      !artifacts.some((candidate) => candidate.id === artifactReference) &&
      normalizeUUID(artifactReference) === artifactReference;
    const identified = checkedWholeId
      ? await documentByWholeId(
          client,
          artifactReference,
          read,
          (artifact) => (artifact.issue_key ?? null) === null && artifact.project === owner.project
        )
      : undefined;
    const candidates = identified === undefined ? artifacts : [identified.artifact, ...artifacts];
    const artifact =
      checkedWholeId && !deleted
        ? artifactByReference(candidates, artifactReference, owner, canonical)
        : await liveOrDeletedByReference(
            client,
            candidates,
            artifactReference,
            owner,
            { canonical, deleted, read },
            () => listWithDeleted(client, owner, read)
          );
    const found =
      [routed, identified].find((candidate) => candidate?.artifact.id === artifact.id) ??
      listedDocument(artifact);
    return resolvedDocument(owner, found);
  }
  const issue = await client.getIssue(owner.issue, read);
  const issueArtifacts = issue.artifacts ?? [];
  if (artifactReference === undefined || artifactReference === "spec") {
    const artifact = issueArtifacts.find(
      (candidate) => candidate.primary || candidate.id === issue.primary_artifact_id
    );
    if (!artifact) {
      throw new DocumentNotFoundError(
        documentReferenceProblem(artifactReference ?? "spec", issueArtifacts, {
          kind: "issue",
          issue: issue.key,
        })
      );
    }
    return { owner, issue, artifact };
  }
  const issueOwner: Owner = { kind: "issue", issue: issue.key };
  if (retired) {
    try {
      const found = await issueDocumentToRead(
        client,
        issue.key,
        issueArtifacts,
        artifactReference,
        canonical,
        read
      );
      return resolvedDocument(owner, found, issue);
    } catch (error) {
      if (
        !(error instanceof DocumentNotFoundError) ||
        (!deleted && normalizeUUID(artifactReference) === artifactReference)
      ) {
        throw error;
      }
    }
  }
  const artifact = await liveOrDeletedByReference(
    client,
    issueArtifacts,
    artifactReference,
    issueOwner,
    { canonical, deleted, read },
    () => listWithDeleted(client, issueOwner, read)
  );
  return { owner, issue, artifact };
}

export interface DocumentTargets {
  readonly owner: Owner | null;
  documentOwner(): Owner;
  resolveDocument(owner: Owner, reference: string | undefined): Promise<ResolvedArtifact>;
  readonly checkDocumentSelectors: (() => Promise<ResolvedArtifact>) | undefined;
}

function foundSelector(
  result: PromiseSettledResult<ResolvedArtifact>
): ResolvedArtifact | undefined {
  if (result.status === "fulfilled") return result.value;
  if (result.reason instanceof DocumentNotFoundError) return undefined;
  throw result.reason;
}

function selectorOutcome(document: ResolvedArtifact | undefined): string {
  const artifact = document?.artifact;
  return artifact === undefined ? "names no document" : `names ${artifact.name} (${artifact.id})`;
}

async function agreeOnDocument(
  tool: string,
  explicit: string,
  ref: string,
  bare: Promise<ResolvedArtifact>,
  canonical: Promise<ResolvedArtifact>
): Promise<ResolvedArtifact> {
  const [bareResult, canonicalResult] = await Promise.allSettled([bare, canonical]);
  const byId = foundSelector(bareResult);
  const byRef = foundSelector(canonicalResult);
  if (byId === undefined || byRef === undefined) {
    throw new DocumentNotFoundError(
      `Document not found: --artifact ${explicit} ${selectorOutcome(byId)}; --ref ${ref} ${selectorOutcome(byRef)}.`
    );
  }
  if (byId.artifact.id !== byRef.artifact.id) {
    throw new ToolInputError(tool, [
      `--artifact ${explicit} ${selectorOutcome(byId)}, but --ref ${ref} ${selectorOutcome(byRef)}. Use only one selector.`,
    ]);
  }
  return byRef;
}

export async function documentTargets(
  client: DispatchClient,
  resolution: OwnerResolution,
  { tool, args }: Pick<DispatchCallCheckInput, "tool" | "args">,
  reading?: Pick<Reading, "cut">
): Promise<DocumentTargets> {
  const read: AsOfRead = reading?.cut ?? {};
  const ref = refForOwner(tool, args, resolution.ref);
  const refDocument =
    ref?.kind === "artifact" || (ref?.kind === "block" && ref.item === undefined)
      ? ref.id
      : ref?.artifact;
  const owner: Owner | null =
    resolution.owner?.kind === "issue"
      ? { kind: "issue", issue: await resolveExistingIssue(client, resolution.owner.issue, read) }
      : resolution.owner;
  const refOwner = ref?.owner;
  const usesRef = (target: Owner, reference: string | undefined) =>
    reference !== undefined &&
    reference === refDocument &&
    (target.kind === "issue"
      ? refOwner?.kind === "issue" && refOwner.issue === target.issue
      : refOwner?.kind === "project" && refOwner.project === target.project);
  const resolve = (target: Owner, reference: string | undefined, canonical: boolean) =>
    resolveArtifact(client, target, reference, { canonical, read, retired: reading !== undefined });
  const explicit = optionalString(args, "artifact");
  const refText = optionalString(resolution.args, "ref");
  let checked: Promise<ResolvedArtifact> | undefined;
  const checkDocumentSelectors =
    owner !== null &&
    explicit !== undefined &&
    refText !== undefined &&
    usesRef(owner, explicit) &&
    normalizeUUID(explicit) !== undefined
      ? () =>
          (checked ??= agreeOnDocument(
            tool,
            explicit,
            refText,
            resolve(owner, explicit, false),
            resolve(owner, explicit, true)
          ))
      : undefined;
  return {
    owner,
    checkDocumentSelectors,
    documentOwner: () => {
      if (owner === null) throw new Error("issue or project is required");
      return owner;
    },
    resolveDocument: (documentOwner, reference) => {
      const canonical = usesRef(documentOwner, reference);
      return canonical && checkDocumentSelectors !== undefined
        ? checkDocumentSelectors()
        : resolve(documentOwner, reference, canonical);
    },
  };
}

export async function resolveIssueDocument(
  client: DispatchClient,
  issue: string,
  reference: string | ParsedDispatchRef
): Promise<ResolvedArtifact> {
  const owner = { kind: "issue", issue } as const;
  if (typeof reference === "string") return resolveArtifact(client, owner, reference);
  if (
    reference.owner.kind !== "issue" ||
    reference.owner.issue !== issue ||
    (reference.kind !== "artifact" && reference.kind !== "spec")
  ) {
    throw new DocumentNotFoundError(`the reference does not name a document of issue ${issue}`);
  }
  return resolveArtifact(client, owner, reference.id, { canonical: true });
}

export async function resolveIssueDocumentId(
  client: DispatchClient,
  issue: string,
  reference: string | ParsedDispatchRef
): Promise<string> {
  return (await resolveIssueDocument(client, issue, reference)).artifact.id;
}
const documentHintLimit = 8;

function documentReferenceProblem(
  reference: string,
  documents: readonly (Pick<Artifact, "slug" | "name"> & { readonly kind?: Artifact["kind"] })[],
  owner: Owner,
  ambiguous = false
): string {
  const scope = owner.kind;
  const busy = !ambiguous && documents.length > documentHintLimit;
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
  return ambiguous
    ? `"${reference}" names ${documents.length} documents on this ${scope}; use a slug: ${list}`
    : `document "${reference}" not found by slug; this ${scope}'s documents: ${list}`;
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
  artifact: Artifact,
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
export function approvalLine(
  artifact: Pick<Artifact, "approval" | "role" | "slug" | "issue_key">,
  issueClosed: boolean,
  retired = false
): string | undefined {
  const approval = artifact.approval;
  if (approval === undefined || approval.state === "draft") return undefined;
  const content =
    approval.content_sha256 === undefined
      ? ""
      : `, content sha256:${approval.content_sha256}${approval.content_sha256_source === "backfill" ? " (hashed after approval)" : ""}`;
  const by = approval.by?.id ?? "unknown";
  const approver =
    approval.kind === "plan_review"
      ? `plan review (${by})`
      : approval.kind === "parent_owner"
        ? `parent architect (${by})`
        : by;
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
  const latest = newestVersion(artifact.versions ?? [])?.number ?? 0;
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
  artifact: Artifact,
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
    if (error instanceof DocumentNotFoundError) return "not-found";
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

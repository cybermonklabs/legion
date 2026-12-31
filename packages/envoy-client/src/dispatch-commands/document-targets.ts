import type { Artifact } from "@legion/contracts";
import type { ArtifactBlock } from "@legion/contracts/dispatch-api-v2";
import { commandLine } from "../dispatch-command";
import {
  type AsOfRead,
  type DispatchClient,
  type DocumentArtifact,
  ListMovedError,
} from "../dispatch-http";
import { dispatchDocumentRef, type Owner } from "../dispatch-owner";
import { ambiguousDocumentProblem, missingDocumentProblem } from "../document-names";
import { ToolInputError } from "../tool-input-errors";
import { orLeftOut, type Reading } from "./as-of";
import { ownerConflictProblems, resolveOwnerArguments } from "./check";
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

function artifactByReference(
  artifacts: readonly DocumentArtifact[],
  artifactReference: string,
  owner: Owner,
  canonical: boolean
): DocumentArtifact {
  const bySlug = artifacts.find((candidate) => candidate.slug === artifactReference);
  if (canonical && bySlug !== undefined) return bySlug;
  const byId = artifacts.find((candidate) => candidate.id === artifactReference);
  if (byId !== undefined) return byId;
  if (bySlug !== undefined) return bySlug;
  const byName = artifacts.filter((candidate) => candidate.name === artifactReference);
  if (byName.length > 1) {
    throw new Error(ambiguousDocumentProblem(artifactReference, byName, owner.kind));
  }
  const [artifact] = byName;
  if (artifact === undefined) {
    throw new DocumentNotFoundError(missingDocumentProblem(artifactReference, artifacts, owner));
  }
  return artifact;
}

async function liveOrDeletedByReference(
  client: DispatchClient,
  artifacts: readonly DocumentArtifact[],
  reference: string,
  owner: Owner,
  { canonical, deleted, read }: { canonical: boolean; deleted: boolean; read: AsOfRead },
  withDeleted: () => Promise<readonly DocumentArtifact[]>
): Promise<DocumentArtifact> {
  try {
    return artifactByReference(artifacts, reference, owner, canonical);
  } catch (error) {
    if (!(error instanceof DocumentNotFoundError)) throw error;
    let listed: readonly DocumentArtifact[];
    try {
      listed = await withDeleted();
    } catch (failed) {
      throw deleted || failed instanceof ListMovedError ? failed : error;
    }
    let found: DocumentArtifact;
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
  read: AsOfRead = {},
  reference?: string
): Promise<readonly DocumentArtifact[]> {
  return owner.kind === "project"
    ? client.listProjectDocuments(owner.project, { includeDeleted: true, reference }, read)
    : client.listIssueArtifacts(owner.issue, read, { includeDeleted: true });
}

async function documentByWholeId(
  client: DispatchClient,
  reference: string,
  read: AsOfRead,
  owns: (artifact: Pick<Artifact, "issue_key" | "project">) => boolean
): Promise<DocumentArtifact | undefined> {
  if (normalizeUUID(reference) !== reference) return undefined;
  let artifact: DocumentArtifact;
  try {
    artifact = await client.getArtifact(reference, read);
  } catch (error) {
    if (dispatchAnswered(error, 404)) return undefined;
    throw error;
  }
  return owns(artifact) ? artifact : undefined;
}

async function issueDocumentToRead(
  client: DispatchClient,
  issueKey: string,
  listed: readonly Artifact[],
  reference: string,
  canonical: boolean,
  read: AsOfRead
): Promise<DocumentArtifact> {
  const owner: Owner = { kind: "issue", issue: issueKey };
  const byListedSlug = listed.find((candidate) => candidate.slug === reference);
  const byListedId = listed.find((candidate) => candidate.id === reference);
  const bySlug = async (): Promise<DocumentArtifact | undefined> => {
    const found = await client
      .getIssueArtifact(issueKey, reference, read)
      .catch((error: unknown) => {
        if (dispatchAnswered(error, 400) && error.code === "ARTIFACT_REFERENCE_AMBIGUOUS") {
          return undefined;
        }
        throw error;
      });
    return found?.slug === reference ? found : undefined;
  };
  if (canonical) {
    if (byListedSlug !== undefined) return byListedSlug;
    const slugged = await bySlug();
    if (slugged !== undefined) return slugged;
  }
  if (byListedId !== undefined) return byListedId;
  const identified = await documentByWholeId(
    client,
    reference,
    read,
    (artifact) => artifact.issue_key === issueKey
  );
  if (identified !== undefined) return identified;
  try {
    return artifactByReference(listed, reference, owner, canonical);
  } catch (error) {
    if (canonical || !(error instanceof DocumentNotFoundError)) throw error;
    const slugged = await bySlug();
    if (slugged === undefined) throw error;
    return slugged;
  }
}

function resolvedDocument(
  owner: Owner,
  artifact: DocumentArtifact,
  issue?: ResolvedArtifact["issue"]
): ResolvedArtifact {
  return {
    owner,
    ...(issue === undefined ? {} : { issue }),
    artifact,
    ...("retired" in artifact && artifact.retired === true ? { retired: true as const } : {}),
  };
}

function routeSettlesBareReference(
  routed: Pick<Artifact, "id" | "slug">,
  reference: string
): boolean {
  return (
    routed.id === reference || (routed.slug === reference && normalizeUUID(reference) === undefined)
  );
}

export async function resolveArtifact(
  client: DispatchClient,
  owner: Owner,
  artifactReference: string | undefined,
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
  if (owner.kind === "project") {
    if (artifactReference === undefined) {
      throw new Error("artifact is required for a project document");
    }
    const routed = await client
      .getProjectArtifact(owner.project, artifactReference, read)
      .catch((error: unknown) => {
        if (deleted && dispatchAnswered(error, 410)) return undefined;
        throw error;
      });
    if (
      routed !== undefined &&
      (canonical || routeSettlesBareReference(routed, artifactReference))
    ) {
      return resolvedDocument(owner, routed);
    }
    const withRouted = (documents: readonly DocumentArtifact[]): readonly DocumentArtifact[] =>
      routed === undefined
        ? documents
        : [routed, ...documents.filter((candidate) => candidate.id !== routed.id)];
    const artifacts = withRouted(
      await client.listProjectDocuments(owner.project, { reference: artifactReference }, read)
    );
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
    const candidates = identified === undefined ? artifacts : [identified, ...artifacts];
    let artifact: DocumentArtifact;
    try {
      artifact =
        checkedWholeId && !deleted
          ? artifactByReference(candidates, artifactReference, owner, canonical)
          : await liveOrDeletedByReference(
              client,
              candidates,
              artifactReference,
              owner,
              { canonical, deleted, read },
              () => listWithDeleted(client, owner, read, artifactReference)
            );
    } catch (error) {
      if (read.asOf !== undefined || !(error instanceof DocumentNotFoundError)) throw error;
      const documents = withRouted(await client.listProjectDocuments(owner.project));
      throw new DocumentNotFoundError(missingDocumentProblem(artifactReference, documents, owner));
    }
    return resolvedDocument(owner, artifact);
  }
  const issue = await client.getIssue(owner.issue, read);
  const issueArtifacts = issue.artifacts ?? [];
  if (artifactReference === undefined || artifactReference === "spec") {
    const artifact = issueArtifacts.find(
      (candidate) => candidate.primary || candidate.id === issue.primary_artifact_id
    );
    if (!artifact) {
      throw new DocumentNotFoundError(
        missingDocumentProblem(artifactReference ?? "spec", issueArtifacts, {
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
}

export async function documentTargets(
  client: DispatchClient,
  resolution: OwnerResolution,
  reading?: Pick<Reading, "cut">
): Promise<DocumentTargets> {
  const read: AsOfRead = reading?.cut ?? {};
  const refDocument =
    resolution.ref?.kind === "artifact" ? resolution.ref.id : resolution.ref?.artifact;
  const owner: Owner | null =
    resolution.owner?.kind === "issue"
      ? { kind: "issue", issue: await resolveExistingIssue(client, resolution.owner.issue, read) }
      : resolution.owner;
  return {
    owner,
    documentOwner: () => {
      if (owner === null) throw new Error("issue or project is required");
      return owner;
    },
    resolveDocument: (documentOwner, reference) =>
      resolveArtifact(client, documentOwner, reference, {
        canonical: reference !== undefined && reference === refDocument,
        read,
        retired: reading !== undefined,
      }),
  };
}

export async function resolveIssueDocument(
  client: DispatchClient,
  issue: string,
  reference: string
): Promise<ResolvedArtifact> {
  return await resolveArtifact(client, { kind: "issue", issue }, reference);
}

export async function resolveIssueDocumentId(
  client: DispatchClient,
  issue: string,
  reference: string
): Promise<string> {
  return (await resolveIssueDocument(client, issue, reference)).artifact.id;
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
  const latest = "latest_version" in artifact ? (artifact.latest_version ?? 0) : 0;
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
  const { documentOwner, resolveDocument } = await documentTargets(client, resolution);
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

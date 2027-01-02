import { resolve as resolvePath } from "node:path";
import type {
  Actor,
  Artifact,
  ArtifactBlock,
  EditBlockPrecondition,
  EditOp,
  EditPrecondition,
  UploadPrecondition,
} from "@legion/contracts";
import { uploadStoredName } from "@legion/contracts";
import { goBlankPattern } from "@legion/contracts/go-blank";
import type { BunFile } from "bun";
import { commandName } from "../dispatch-command";
import {
  type AsOfRead,
  type DispatchClient,
  DispatchServiceError,
  type DocumentArtifact,
} from "../dispatch-http";
import { dispatchDocumentRef, documentLabel, issueTopic } from "../dispatch-owner";
import { PICTURE_UPLOAD_MAX_BYTES, readPictureHead } from "../dispatch-pictures";
import { messageFor } from "../errors";
import { decisionBlockLines, declinedAskLines } from "../related-check";
import { ToolInputError } from "../tool-input-errors";
import { otherAdviceLines, renderAdvice } from "./advice";
import { leftOutAt, leftOutWords, printsJson } from "./as-of";
import {
  askOnceWithin,
  asObject,
  type CommandContext,
  type DispatchToolResult,
  DRY_RUN_DEADLINE_MS,
  type DryRunContext,
  type DryRunVerdict,
  defined,
  numberArg,
  optionalBoolean,
  optionalNumber,
  optionalPrecondition,
  optionalString,
  type ReadingContext,
  type ResolvedArtifact,
  stringArg,
  textWithStored,
} from "./context";
import {
  OPEN_BLOCK_ASK_THE_HUMAN,
  OPEN_BLOCK_WAIVED,
  refuseOpenDecisionBlocks,
  refuseRemovingOpenDecisionBlocks,
} from "./decision-blocks";
import {
  approvalLine,
  documentPlaysPlan,
  liveBlocks,
  retiredLine,
  type VersionApprovalReview,
  versionApprovalLine,
} from "./document-targets";
import { dispatchAnswered, endedSentence, refusalWithCode, unansweredDryRun } from "./failures";
import { indexOwedLines } from "./index-owed";
import { comparedByMeaning } from "./meaning-check";
import { attributeValueText } from "./one-line-json";
import { openAnchoredThreads, waitsOnPerson } from "./render-item";
import {
  documentResultDetails,
  documentTopic,
  followedAskDetails,
  notSubscribed,
  resolvedTopic,
  withWriteRecipients,
  writeResultDetails,
} from "./results";
import { approvalFormLines } from "./spec-form";
import {
  artifactTextCheck,
  documentFileBytes,
  type StoredTextCheck,
  storedTextCheckFailed,
  uploadedFile,
} from "./stored-text";
import { deleteCountOf, documentTrailer, liveTextAsks, settledAskLines } from "./text-asks";
import {
  artifactNameExistsProblem,
  artifactUnderName,
  uploadIsDocument,
  uploadKindOf,
} from "./upload-checks";
import { leavesOutVersion, newestVersion, readUploadedFile, versionsOf } from "./uploaded-file";

const BLOCK_OPENING_CHARS = 60;

function tablePartId(id: string | undefined, asOf: string | undefined): string {
  if (id === undefined) return `id ${leftOutWords(asOf)}`;
  return id === "" ? "no id yet" : `id ${id}`;
}

async function listDocumentBlocks(
  client: DispatchClient,
  artifact: Pick<Artifact, "id" | "name">,
  read: AsOfRead = {}
): Promise<{
  text: string;
  token: string | undefined;
  deleteCount: number | undefined;
  version: number | null;
}> {
  const live = await liveBlocks(client, artifact, read);
  const { bytes, blocks } = live;
  const decoder = new TextDecoder();
  const lines = [
    `Blocks of ${artifact.name}, in document order, each indented under the block holding it: id, type, (token; anchored comments and asks), opening words, then typed-block attributes, where each non-empty attribute prints on one line; a string list prints as one-line JSON, and any other string holding a quote, a backslash, "##[", or a control, format or line-separator character prints as one JSON string. A table lists its rows by the index delete_row takes and its cells by the row and the column delete_column takes.`,
  ];
  const holders: ArtifactBlock[] = [];
  for (const block of blocks) {
    while (holders.length > 0 && block.from >= (holders.at(-1)?.to ?? 0)) holders.pop();
    const indent = "  ".repeat(holders.length);
    const flat = decoder.decode(bytes.subarray(block.from, block.to)).replace(/\s+/g, " ").trim();
    const points = Array.from(flat);
    const opening =
      points.length > BLOCK_OPENING_CHARS
        ? `${points.slice(0, BLOCK_OPENING_CHARS).join("")}…`
        : flat;
    const { asOf } = read;
    const id: string | undefined = block.id;
    const shownId = id === undefined ? `(id ${leftOutWords(asOf)})` : id;
    const token = block.token ?? (asOf === undefined ? "no token" : `token ${leftOutAt(asOf)}`);
    const references: ArtifactBlock["references"] | undefined = block.references;
    const anchored =
      references === undefined
        ? `anchored comments and asks ${leftOutWords(asOf)}`
        : `${references.comments} comment${references.comments === 1 ? "" : "s"}, ${references.asks} ask${references.asks === 1 ? "" : "s"}`;
    lines.push(`${indent}${shownId} ${block.type} (${token}; ${anchored}): ${opening}`);
    for (const { name, kind, value } of block.attributes ?? []) {
      if (value === "") continue;
      lines.push(`${indent}  ${name}: ${attributeValueText(kind, value)}`);
    }
    if (block.type === "table") {
      if (block.table === undefined) {
        lines.push(
          `${indent}  This Dispatch does not report table rows yet, so no row or column index is listed.`
        );
      } else {
        for (const row of block.table.rows ?? []) {
          lines.push(`${indent}  row ${row.index}, ${tablePartId(row.id, asOf)}`);
          for (const cell of row.cells ?? []) {
            const under = cell.header === "" ? "" : `, under ${JSON.stringify(cell.header)}`;
            lines.push(
              `${indent}    row ${cell.row} column ${cell.column}, ${tablePartId(cell.id, asOf)}${under}: ${cell.text === "" ? "(empty)" : cell.text}`
            );
          }
        }
      }
    }
    holders.push(block);
  }
  return {
    text: lines.join("\n"),
    token: live.token,
    deleteCount: live.deleteCount,
    version: live.version,
  };
}

function withUnguardedBlocks(error: unknown): unknown {
  if (!dispatchAnswered(error, 409) || error.code !== "PRECONDITION_FAILED") return error;
  const unguarded = error.unguardedBlocks ?? [];
  if (unguarded.length === 0) return error;
  return new DispatchServiceError(
    error.code,
    error.status,
    `${error.message}\nBlock guard: this edit would remove ${guardedBlockList(unguarded, "block")}. A guard names a block as {id, token} in precondition.blocks (--precondition-json), at the token your own read listed.`,
    error
  );
}

function guardedBlockList(blocks: readonly EditBlockPrecondition[], kind: string): string {
  const count = blocks.length === 1 ? `a ${kind}` : `${blocks.length} ${kind}s`;
  return `${count} the guard did not name: ${blocks.map((block) => `${block.id} (token ${block.token})`).join(", ")}`;
}

const NO_TOKEN_RETURNED =
  "This edit did not carry the document's token, so read the document again before an edit that needs one.";

export async function docEditCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input, linkBase, documentOwner, resolveDocument } = context;
  const given = optionalNumber(args, "delete_count");
  const resolved = await resolveDocument(documentOwner(), optionalString(args, "artifact"));
  const ops = args.ops as EditOp[];
  const summary = optionalString(args, "summary");
  const precondition = optionalPrecondition<EditPrecondition>(args);
  await refuseRemovingOpenDecisionBlocks(client, input.tool, resolved, ops);
  const deleteCount = given ?? (await deleteCountOf(client.docRead(resolved.artifact.id)));
  const edited = await client
    .docEdit(resolved.artifact.id, {
      ops,
      ...(summary === undefined ? {} : { summary }),
      ...(precondition === undefined ? {} : { precondition }),
      ...(deleteCount === undefined ? {} : { delete_count: deleteCount }),
      actor,
    })
    .catch((error: unknown) => {
      throw withUnguardedBlocks(error);
    });
  const retyped = ops.filter((operation) => operation.op === "retype").length;
  const versionText =
    edited.version === null ? "no new version" : `version ${edited.version.number}`;
  const retypedText = retyped === 0 ? "" : `; retyped ${retyped} block${retyped === 1 ? "" : "s"}`;
  const nothingChanged = edited.changed === false;
  const head = nothingChanged
    ? `Applied ${edited.applied} ops${retypedText}; nothing changed (${versionText})`
    : `Applied ${edited.applied} ops${retypedText} (${versionText})`;
  const unchangedOps = edited.unchanged_ops ?? [];
  const unchangedText =
    unchangedOps.length === 0
      ? ""
      : `; ${unchangedOps.length === 1 ? "operation" : "operations"} ${unchangedOps.join(", ")} changed nothing`;
  const lostOps = edited.lost_ops;
  const lostText =
    lostOps === undefined || (lostOps !== null && lostOps.length === 0)
      ? ""
      : lostOps === null
        ? "; could not confirm this edit survived, because the live document is being reloaded or holds a tree too deep to read, or because Dispatch ran out of time to check — re-read it"
        : `; ${versionText} carries text the live document no longer has: a concurrent change removed what ${lostOps.length === 1 ? "operation" : "operations"} ${lostOps.join(", ")} wrote — re-read the document`;
  const applied = `${head}${unchangedText}${lostText}`;
  const editAskText =
    ops
      .map(
        (operation) =>
          /^:{3,}ask\{.*\n([\s\S]*)/mu.exec(operation.markdown ?? operation.with ?? "")?.[1]
      )
      .find((text) => text !== undefined) ??
    resolved.issue?.title ??
    "";
  const appliedLine = `${applied}${await notSubscribed(resolvedTopic(resolved), input.subscriptions)}`;
  const advice = await comparedByMeaning(
    context,
    {
      line: appliedLine,
      project: resolved.artifact.project,
      issue: resolved.artifact.issue_key,
      document: resolved.artifact.id,
      checked: "ask_blocks",
    },
    edited.advice
  );
  const checkLines = decisionBlockLines(advice, {
    project: resolved.artifact.project,
    text: editAskText,
    linkBase,
  });
  const declinedLines =
    resolved.issue === undefined
      ? []
      : declinedAskLines(edited.advice, resolved.issue.key, linkBase);
  const adviceLines = await otherAdviceLines(() =>
    renderAdvice(input.tool, resolvedTopic(resolved).label, edited.advice, {
      isPlan: documentPlaysPlan(resolved.artifact),
    })
  );
  const written = edited.written;
  const writtenLines = written === undefined || written === "" ? [] : [written];
  const unguarded = edited.unguarded_blocks ?? [];
  const unguardedLines =
    unguarded.length === 0
      ? []
      : [
          `Block guard: this edit rewrote in place ${guardedBlockList(unguarded, "typed block")}; compare ${unguarded.length === 1 ? "its token with the one" : "their tokens with the ones"} you read.`,
        ];
  const tokenTrailer = [
    ...documentTrailer(edited.token, deleteCount),
    ...(edited.token === undefined ? [NO_TOKEN_RETURNED] : []),
  ];
  return withWriteRecipients(
    {
      text: [
        appliedLine,
        ...checkLines,
        ...declinedLines,
        ...unguardedLines,
        ...writtenLines,
        ...tokenTrailer,
        ...adviceLines,
      ].join("\n"),
      details: writeResultDetails(resolved, {
        applied: edited.applied,
        ...(edited.version === null ? {} : { version: edited.version.number }),
        ...(nothingChanged ? { changed: false } : {}),
        ...(lostOps === undefined ? {} : { lost_ops: lostOps }),
        ...(unguarded.length === 0 ? {} : { unguarded_blocks: unguarded }),
        ...(edited.token === undefined ? {} : { token: edited.token }),
        ...(advice === undefined ? {} : { advice }),
      }),
    },
    edited
  );
}

export async function docReadCommand(
  context: ReadingContext<CommandContext>
): Promise<DispatchToolResult> {
  const { args, client, ownerArguments, shown, documentOwner, resolveDocument, reading } = context;
  const { cut } = reading;
  const { agentArtifact } = ownerArguments;
  const blocks = optionalBoolean(args, "blocks") === true;
  if (agentArtifact !== undefined) {
    const artifact = await client.getAgentArtifact(agentArtifact.session, agentArtifact.slug, cut);
    if (blocks) {
      throw new Error(
        `${artifact.name} is an uploaded ${artifact.kind}, not a document, so it has no blocks. Read it with dispatch doc-read without --blocks.`
      );
    }
    return readUploadedFile(
      client,
      artifact,
      { session: agentArtifact.session, artifact: artifact.slug },
      optionalNumber(args, "version") ?? agentArtifact.version,
      `agent/${agentArtifact.session}`,
      shown,
      cut
    );
  }
  const artifactReference =
    optionalString(args, "artifact") ??
    (ownerArguments.ref?.kind === "spec" || ownerArguments.ref?.kind === "artifact"
      ? ownerArguments.ref.id
      : undefined);
  const resolved = await resolveDocument(
    documentOwner(),
    artifactReference,
    blocks ? [] : ["open_asks"]
  );
  const retired = resolved.retired === true ? [retiredLine(resolved)] : [];
  const version = optionalNumber(args, "version") ?? ownerArguments.ref?.version;
  if (blocks) {
    if (resolved.artifact.kind === "file" || resolved.artifact.kind === "image") {
      throw new Error(
        `${resolved.artifact.name} is an uploaded ${resolved.artifact.kind}, not a document, so it has no blocks. Read it with dispatch doc-read without --blocks.`
      );
    }
    const listed = await listDocumentBlocks(client, resolved.artifact, cut);
    const trailer = [
      ...documentTrailer(listed.token, listed.deleteCount),
      `Document version: ${listed.version === null ? "none yet" : listed.version}`,
      ...retired,
    ];
    return {
      text: `${listed.text}\n\n${trailer.join("\n")}`,
      details:
        resolved.owner.kind === "project"
          ? {
              project: resolved.artifact.project,
              document: documentLabel(resolved.artifact.project, resolved.artifact.slug),
            }
          : { issue: resolved.issue?.key },
    };
  }
  let artifact = resolved.artifact;
  const kind: Artifact["kind"] | undefined = artifact.kind;
  const kindUnread = versionsOf(artifact) === undefined && kind === undefined;
  if (kindUnread || (version !== undefined && leavesOutVersion(artifact, version))) {
    artifact = await client.getArtifact(artifact.id, cut);
  }
  const versions = versionsOf(artifact) ?? [];
  const probed =
    version !== undefined
      ? versions.find((entry) => entry.number === version)
      : kind === undefined
        ? newestVersion(versions)
        : undefined;
  const storedAsBytes = probed?.sha256 !== undefined;
  if (kind === "file" || kind === "image" || storedAsBytes) {
    return readUploadedFile(
      client,
      "versions" in artifact ? artifact : await client.getArtifact(artifact.id, cut),
      resolved.owner.kind === "project"
        ? {
            project: artifact.project,
            document: documentLabel(artifact.project, artifact.slug),
          }
        : { issue: resolved.issue?.key },
      version,
      resolved.owner.kind === "project" ? resolved.owner.project : resolved.owner.issue,
      shown,
      cut,
      retired
    );
  }
  const documentPromise = client.docRead(resolved.artifact.id, version, cut);
  const threadsPromise = openAnchoredThreads(client, resolved, cut);
  const threadsResultPromise = threadsPromise.then(
    (value) => ({ status: "fulfilled" as const, value }),
    (reason) => ({ status: "rejected" as const, reason })
  );
  const document = await documentPromise;
  const threadsResult = await threadsResultPromise;
  if (threadsResult.status === "rejected") throw threadsResult.reason;
  const threads = threadsResult.value;
  const approval =
    version === undefined
      ? approvalLine(
          resolved.artifact,
          typeof resolved.issue?.closed_at === "string",
          resolved.retired === true
        )
      : versionApprovalLine(
          version,
          await recordedVersionReview(client, resolved, version, cut),
          resolved.retired === true
        );
  const settled = version === undefined ? settledAskLines(liveTextAsks(document)) : [];
  const trailer = [
    ...documentTrailer(
      "token" in document ? document.token : undefined,
      "delete_count" in document && typeof document.delete_count === "number"
        ? document.delete_count
        : undefined
    ),
    ...settled,
    ...("sha256" in document && document.sha256 !== undefined
      ? [`Content: sha256:${document.sha256}`]
      : []),
    ...retired,
    ...(approval === undefined ? [] : [approval]),
  ];
  return {
    ...textWithStored(
      "",
      document.markdown,
      [
        "",
        ...(trailer.length === 0 ? [] : [trailer.join("\n")]),
        ...(threads.length === 0 ? [] : ["Open anchored threads:", ...threads]),
      ].join("\n\n")
    ),
    details:
      resolved.owner.kind === "project"
        ? {
            project: resolved.artifact.project,
            document: `${resolved.artifact.project}/${resolved.artifact.slug}`,
          }
        : { issue: resolved.issue?.key },
  };
}

interface EarlierReview {
  readonly version: number;
  readonly actor: Pick<Actor, "kind" | "id">;
  readonly state: string;
}

const legacyCarryReason = new RegExp(
  "^Carried forward from the approval of version ([1-9][0-9]{0,8}): (?:" +
    [
      "the answer to a decision block was the whole change since it",
      "this version's text is that version's, unchanged",
      "this version's text is that version's, with the questions it showed resolved open again",
      "this version's text is version [1-9][0-9]{0,8}'s, unchanged, which that approval was carried to",
      ".+, were the whole change since it",
      ".+, were the whole change since version [1-9][0-9]{0,8}, which that approval was carried to",
    ].join("|") +
    ")[.]$",
  "s"
);

function corroboratedLegacyCarry(
  version: number,
  reason: string | null | undefined,
  actor: EarlierReview["actor"],
  earlierReviews: readonly EarlierReview[]
): number | undefined {
  const namedVersion = legacyCarryReason.exec(reason ?? "")?.[1];
  if (namedVersion === undefined || !actor?.kind || !actor.id) return undefined;
  const origin = Number(namedVersion);
  if (origin >= version) return undefined;
  const latest = earlierReviews.find(
    (review) =>
      review.version === origin && review.actor?.kind === actor.kind && review.actor.id === actor.id
  );
  return latest?.state === "approved" ? origin : undefined;
}

async function recordedVersionReview(
  client: DispatchClient,
  resolved: ResolvedArtifact,
  version: number,
  cut: AsOfRead | undefined
): Promise<VersionApprovalReview | undefined> {
  const { artifact, issue } = resolved;
  if (cut === undefined) {
    const reviews = await client.getArtifactReviews(artifact.id);
    const index = reviews.findIndex((review) => review.version === version);
    const review = reviews[index];
    if (review?.state !== "approved" || review.carries_version !== undefined) return review;
    const earlierReviews = reviews
      .slice(index + 1)
      .filter((earlier) => earlier.artifact_id === artifact.id);
    return {
      ...review,
      carries_version: corroboratedLegacyCarry(
        version,
        review.reason,
        review.actor,
        earlierReviews
      ),
    };
  }

  const pageSize = 200;
  const snapshotReview = artifact.approval;
  const earlierReviews: (EarlierReview & { readonly seq: number })[] = [];
  let after = 0;
  let review: VersionApprovalReview | undefined;
  while (true) {
    const page =
      issue === undefined
        ? await client.getArtifactEvents(artifact.id, after, pageSize, cut)
        : await client.getIssueEvents(issue.key, after, pageSize, cut);
    for (const event of page) {
      if (event.type !== "artifact.approved" && event.type !== "artifact.changes_requested")
        continue;
      const { payload } = event;
      if (payload.artifact_id !== artifact.id || typeof payload.version !== "number") continue;
      const state = event.type === "artifact.approved" ? "approved" : "changes_requested";
      if (payload.version !== version) {
        if (payload.version < version) {
          earlierReviews.push({
            version: payload.version,
            actor: event.actor,
            seq: event.seq,
            state,
          });
        }
        continue;
      }
      const snapshotCarry =
        snapshotReview?.seq === event.seq && snapshotReview.version === version
          ? snapshotReview.carries_version
          : undefined;
      const recordedCarry =
        payload.carries_version === undefined ? snapshotCarry : payload.carries_version;
      review = {
        ...payload,
        carries_version:
          recordedCarry === undefined && state === "approved"
            ? corroboratedLegacyCarry(
                version,
                payload.reason,
                event.actor,
                earlierReviews.filter((earlier) => earlier.seq < event.seq).reverse()
              )
            : recordedCarry,
        actor: event.actor,
        created_at: event.created_at,
        state,
      };
    }
    const last = page.at(-1);
    if (page.length < pageSize || last === undefined) return review;
    if (last.seq <= after) {
      throw new Error(`Document approval history returned no event after ${after}`);
    }
    after = last.seq;
  }
}

const APPROVAL_REQUEST_OPEN_BLOCKS = {
  // kept for one release: stored-ask-state
  decidedBy: "live",
  effect:
    "Approving the document means agreeing to every point in it, and an open block is a question the human has not decided yet.",
  remedy:
    "Do not request approval over an open block, even when a human asked for it. " +
    OPEN_BLOCK_ASK_THE_HUMAN +
    " Their answer is held on the ask, not in the text: Dispatch records its state, and who answered and when, on the block's opening line, which settles into a version on its own about two seconds later and changes no word of the text, so once every block is answered, request approval of the latest version, after any version a line above says to wait for. When the answer changes design text outside the block, rewrite that text (never to restate the answer), then request approval once the human has agreed to every point in the new version, with a one-sentence --summary naming what changed since any earlier approval. " +
    OPEN_BLOCK_WAIVED +
    ", write their decision into the text with dispatch doc-edit, then request approval again once the human has agreed to every point in the new version. The call opens the request, or hands an open one back to the human.",
} as const;

export async function requestApprovalCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input, ownerArguments, documentOwner, resolveDocument } = context;
  const artifactReference =
    optionalString(args, "artifact") ??
    (ownerArguments.ref?.kind === "spec" || ownerArguments.ref?.kind === "artifact"
      ? ownerArguments.ref.id
      : undefined);
  const owner = documentOwner();
  const resolved = await resolveDocument(owner, artifactReference, ["conversation_nodes"]).catch(
    (error: unknown) => {
      if (
        owner.kind !== "issue" ||
        !dispatchAnswered(error, 400) ||
        error.code !== "INVALID_QUERY"
      ) {
        throw error;
      }
      return resolveDocument(owner, artifactReference);
    }
  );
  await refuseOpenDecisionBlocks(client, resolved, {
    call: `dispatch ${commandName(input.tool)}`,
    ...APPROVAL_REQUEST_OPEN_BLOCKS,
  });
  const includeVerification = optionalBoolean(args, "include_verification") === true;
  const result = await client
    .requestApproval(resolved.artifact.id, {
      actor,
      summary: stringArg(args, "summary"),
      ...defined("asked_of", optionalString(args, "asked_of")),
      ...(includeVerification ? { include_verification: true } : {}),
    })
    .catch((error: unknown) => Promise.reject(refusalWithCode(error)));
  const json = printsJson(args);
  const jsonText = json ? JSON.stringify(result, null, 2) : undefined;
  const gaps = result.coverage ?? [];
  const issue = resolved.issue;
  const blocksAdvised =
    issue === undefined || !("conversation_nodes" in issue) || issue.conversation_nodes !== true;
  const coverageLines = result.coverage_unread
    ? [
        `Coverage of ${resolved.artifact.name}: unread. Dispatch could not read what the spec's requirements lack, so no line here says there is no gap; the request is recorded either way. ${blocksAdvised ? "Read the coverage again with dispatch read --issue, and mark each requirement the spec states with a requirement block and write a check that serves it, in the issue's Verification document, before the work starts." : "Read the coverage again with dispatch read --issue."}`,
      ]
    : gaps.length === 0
      ? []
      : [
          `Coverage of ${resolved.artifact.name}: ${gaps.map((gap) => `${gap}.`).join(" ")}${blocksAdvised ? " Mark each requirement the spec states with a requirement block and write a check that serves it, in the issue's Verification document, before the work starts." : ""}`,
        ];
  const trailing = [
    ...approvalFormLines(result, resolved.artifact.name),
    ...coverageLines,
    ...indexOwedLines(result.index_owed),
  ];
  if (result.ask === null) {
    return withWriteRecipients(
      {
        text:
          jsonText ??
          [
            `${resolved.artifact.name} (document id ${resolved.artifact.id}) is already approved at version ${result.version} by ${result.approval.by?.id ?? "unknown"}; no new request was opened. A change outside the ask blocks after approval makes it stale, so request again only for such a version, once the human has agreed to every point in it, with a --summary naming what changed since version ${result.version}. A human's answer to an ask block, or its resolve or decline, writes one version. When the answer, resolve or decline is that version's whole change, the version changes only the block's state, and who answered and when, and the approval carries across it. The version carries the approval only when the person's answer, resolve or decline is its whole change. If text that a person was editing in the browser is settled into the same version, the approval does not carry, and the request goes back to its agent.`,
            ...trailing,
          ].join("\n"),
        details: {
          ...(resolved.owner.kind === "project"
            ? documentResultDetails(resolved.artifact)
            : { issue: resolved.issue?.key }),
          artifact: resolved.artifact.id,
          version: result.version,
        },
      },
      result,
      { json }
    );
  }
  const details = await followedAskDetails(client, result.ask, resolved.artifact);
  const outcome = result.recorded
    ? `Approval requested for ${resolved.artifact.name} (document id ${resolved.artifact.id}) at version ${result.version} (ask ${result.ask.id}).`
    : `The approval request for ${resolved.artifact.name} (document id ${resolved.artifact.id}) at version ${result.version} (ask ${result.ask.id}) already waits on the human, so this call changed nothing: nothing since it last reached the human (a newer version, a human's reply in its thread, or your progress note) left it waiting on you.`;
  const waitsOn = waitsOnPerson(result.ask);
  return withWriteRecipients(
    {
      text:
        jsonText ??
        [
          `${outcome}${waitsOn === undefined ? "" : ` It waits on ${waitsOn}.`} The human's Inbox asks: ${JSON.stringify(result.ask.question)}. The answer arrives as artifact.approved or artifact.changes_requested. An edit before the answer moves this request to the new version and leaves it waiting on you, and a change outside the ask blocks after approval makes the approval stale: either way, request again for the new version once the human has agreed to every point in it, which hands this request back or opens a new one, with a --summary naming what changed since the earlier approval. A human's answer to an ask block, or its resolve or decline, writes one version. When the answer, resolve or decline is that version's whole change, the version changes only the block's state, and who answered and when: an approval carries across it, and this request stays with whoever holds its turn. The version carries an approval only when the person's answer, resolve or decline is its whole change. If text that a person was editing in the browser is settled into the same version, the approval does not carry, and the request goes back to its agent.`,
          ...trailing,
        ].join("\n"),
      details: {
        ...details,
        artifact: resolved.artifact.id,
        version: result.version,
        ...defined("waiting_on_person", waitsOn),
      },
    },
    result,
    { json }
  );
}

export async function planApproveCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, documentOwner, resolveDocument } = context;
  const planOwner = documentOwner();
  const named = optionalString(args, "artifact");
  const byRole =
    named === undefined && planOwner.kind === "issue"
      ? ((await client.getIssue(planOwner.issue, [])).plan_artifact_id ?? "")
      : "";
  const resolved = await resolveDocument(planOwner, named ?? (byRole || "plan.md"));
  const version = numberArg(args, "version");
  const review = await client.planApprove(resolved.artifact.id, { actor, version });
  return withWriteRecipients(
    {
      text: `The plan review approved ${resolved.artifact.name} (document id ${resolved.artifact.id}) at version ${review.version}. Dispatch asks no person for approval. A later version makes this recorded approval stale. In Legion, skill://legion-plan-review says which reviewers to call again.`,
      details: {
        issue: resolved.issue?.key,
        artifact: resolved.artifact.id,
        version: review.version,
      },
    },
    review
  );
}

export async function parentApproveCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client } = context;
  const issue = context.issue();
  const { spec_version, verification_version, divides, carries } = args;
  const answer = await client.sendRoute(
    "POST",
    `/api/v2/issues/${encodeURIComponent(issue)}/parent-approvals`,
    JSON.stringify({ spec_version, verification_version, divides, carries })
  );
  const payload = "payload" in answer ? asObject(answer.payload) : null;
  const reviews = payload?.["reviews"];
  const notice = payload?.["notice"];
  if (
    Array.isArray(reviews) &&
    reviews.length === 0 &&
    typeof notice === "string" &&
    notice !== ""
  ) {
    return withWriteRecipients({ text: notice, details: { issue, reviews, notice } }, payload);
  }
  if (!Array.isArray(reviews) || reviews.length === 0) {
    throw new Error("Dispatch did not return any recorded child design reviews.");
  }
  const lines = reviews.map((raw: unknown) => {
    const review = asObject(raw);
    if (
      typeof review?.["id"] !== "string" ||
      typeof review["version"] !== "number" ||
      typeof review["artifact_id"] !== "string"
    ) {
      throw new Error("Dispatch returned an unreadable child design review.");
    }
    return `${issue}: document ${review["artifact_id"]} v${review["version"]} is approved (review ${review["id"]}).`;
  });
  return withWriteRecipients({ text: lines.join("\n"), details: { issue, reviews } }, payload);
}

export async function artifactRenameCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input, documentOwner, resolveDocument } = context;
  const resolved = await resolveDocument(documentOwner(), stringArg(args, "artifact"));
  const renamed = await client.renameArtifact(resolved.artifact.id, {
    name: stringArg(args, "name"),
    actor,
  });
  const owner = resolvedTopic(resolved);
  return withWriteRecipients(
    {
      text: `Renamed ${resolved.artifact.name} (document id ${renamed.id}) to ${renamed.name} on ${owner.label}; its slug stays ${renamed.slug}, so every reference to it still reads it.${await notSubscribed(owner, input.subscriptions)}`,
      details: writeResultDetails(resolved, { artifact: renamed.id, name: renamed.name }),
    },
    renamed
  );
}

const STORED_KIND_WORDS: Readonly<Record<Artifact["kind"], string>> = {
  doc: "a document",
  file: "a file",
  image: "a picture",
};

async function fileCapRefusal(
  client: () => DispatchClient,
  file: BunFile
): Promise<DispatchServiceError | undefined> {
  const stats = await file.stat().catch(() => undefined);
  if (stats === undefined || !stats.isFile() || stats.size <= PICTURE_UPLOAD_MAX_BYTES) {
    return undefined;
  }
  try {
    const { file_bytes: cap, file_too_large: words } = await client().limits();
    if (stats.size <= cap) return undefined;
    return new DispatchServiceError("CAP_EXCEEDED", 413, words);
  } catch {
    return undefined;
  }
}

export async function artifactCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, client, actor, input, documentOwner, issue, newClient } = context;
  const given = optionalNumber(args, "delete_count");
  const summary = optionalString(args, "summary");
  const name = stringArg(args, "name");
  const content = optionalString(args, "content");
  const path = optionalString(args, "path");
  const precondition = optionalPrecondition<UploadPrecondition>(args);
  const options = {
    name,
    ...(summary === undefined ? {} : { summary }),
    ...(precondition === undefined ? {} : { precondition }),
    actor,
  };
  const artifactOwner = documentOwner();
  const force = optionalBoolean(args, "force") === true;
  const blank = content === undefined || goBlankPattern.test(content);
  const file = path === undefined ? undefined : uploadedFile(input.cwd, path, name);
  const heldBytes = input.uploadBytes === undefined ? undefined : new Uint8Array(input.uploadBytes);
  const documentBytes = file === undefined ? undefined : await documentFileBytes(file, heldBytes);
  const askOnce = () => newClient(askOnceWithin(DRY_RUN_DEADLINE_MS));
  const check = artifactTextCheck({
    tool: input.tool,
    name,
    content,
    bytes: documentBytes,
    force,
    textClient: () => client,
    fileClient: askOnce,
  });
  const stored = await check?.();
  if (stored?.kind === "refused") throw stored.refusal;
  if (stored?.kind === "failed") throw storedTextCheckFailed(stored);
  if (file !== undefined && documentBytes === undefined) {
    const refusal = await fileCapRefusal(askOnce, file);
    if (refusal !== undefined) throw refusal;
  }
  const held =
    (path !== undefined || !blank) &&
    (!force || (given === undefined && uploadIsDocument(args, input.cwd)))
      ? artifactUnderName<DocumentArtifact>(
          artifactOwner.kind === "project"
            ? await client.listProjectDocuments(artifactOwner.project, {
                reference: uploadStoredName(name),
              })
            : await client.listIssueArtifacts(issue()),
          name
        )
      : undefined;
  if (held !== undefined && !force) {
    const kind = await uploadKindOf(name, path, input.cwd, (named) =>
      readPictureHead(resolvePath(input.cwd, named))
    );
    throw new ToolInputError(input.tool, [
      artifactNameExistsProblem(
        "versions" in held ? held : await client.getArtifact(held.id),
        artifactOwner.kind === "project" ? `project ${artifactOwner.project}` : `issue ${issue()}`,
        kind
      ),
    ]);
  }
  const deleteCount =
    given ?? (held?.kind === "doc" ? await deleteCountOf(client.docRead(held.id)) : undefined);
  const carried = deleteCount === undefined ? options : { ...options, delete_count: deleteCount };
  const sent = stored?.kind === "reordered" ? stored.sent : content;
  const reordered = stored?.kind === "reordered" ? stored.lines : [];
  const artifactInput =
    file !== undefined
      ? {
          ...carried,
          file: documentBytes === undefined ? file : new Blob([documentBytes], { type: file.type }),
        }
      : sent !== undefined
        ? { ...carried, content: sent }
        : carried;
  const result =
    artifactOwner.kind === "project"
      ? await client.projectArtifact(artifactOwner.project, artifactInput)
      : await client.artifact(issue(), artifactInput);
  const artifactRef = dispatchDocumentRef(
    artifactOwner.kind === "project" ? artifactOwner.project : issue(),
    result.artifact.slug
  );
  const uploadOwner =
    artifactOwner.kind === "project" ? documentTopic(result.artifact) : issueTopic(issue());
  const adviceLines = renderAdvice(input.tool, uploadOwner.label, result.advice, {
    isPrimarySpec: result.artifact.primary || result.artifact.name === "spec.md",
    isPlan: documentPlaysPlan(result.artifact),
  });
  return withWriteRecipients(
    {
      text: [
        path === undefined && content === undefined
          ? `Made ${result.artifact.name} as an empty document (artifact slug ${result.artifact.slug}; ${artifactRef}). Write in it with dispatch doc-edit.${await notSubscribed(uploadOwner, input.subscriptions)}`
          : `Uploaded ${result.artifact.name} as version ${result.version.number}, ${STORED_KIND_WORDS[result.artifact.kind as Artifact["kind"]]} (kind ${result.artifact.kind}; artifact slug ${result.artifact.slug}; ${artifactRef})${await notSubscribed(uploadOwner, input.subscriptions)}`,
        ...reordered,
        ...adviceLines,
      ].join("\n"),
      details:
        artifactOwner.kind === "project"
          ? {
              ...documentResultDetails(result.artifact),
              version: result.version.number,
              ...(result.advice === undefined ? {} : { advice: result.advice }),
            }
          : {
              issue: issue(),
              artifact: result.artifact.id,
              version: result.version.number,
              ...(result.advice === undefined ? {} : { advice: result.advice }),
            },
    },
    result
  );
}

export async function artifactDryRun(context: DryRunContext): Promise<DryRunVerdict> {
  const { tool, args, cwd, uploadBytes, client } = context;
  const content = optionalString(args, "content");
  const path = optionalString(args, "path");
  let bytes: Uint8Array | undefined;
  if (content === undefined && path !== undefined) {
    const file = uploadedFile(cwd, path, optionalString(args, "name"));
    try {
      bytes = await documentFileBytes(file, uploadBytes);
    } catch (error) {
      return {
        kind: "refused",
        refusal: error instanceof Error ? error : new Error(messageFor(error)),
      };
    }
    if (bytes === undefined) {
      const refusal = await fileCapRefusal(client, file);
      if (refusal !== undefined) return { kind: "refused", refusal };
    }
  }
  const check = artifactTextCheck({
    tool,
    name: stringArg(args, "name"),
    content,
    bytes,
    force: optionalBoolean(args, "force") === true,
    textClient: client,
    fileClient: client,
  });
  if (check === undefined) return { kind: "passed" };
  const subject = content === undefined ? "the file" : "the text";
  const uploadsUnchecked =
    content === undefined
      ? "The call asks once more, and uploads the file unchecked if it gets no answer either."
      : "The call uploads the text unchecked.";
  const unasked = (failure: string, then: string): DryRunVerdict => ({
    kind: "passed",
    warning: `dispatch: warning: ${unansweredDryRun(context, `ask Dispatch about ${subject}`, failure, then)}`,
  });
  let stored: StoredTextCheck;
  try {
    stored = await check();
  } catch (error) {
    return unasked(messageFor(error), "The call is refused for the same reason.");
  }
  if (stored.kind === "kept" || stored.kind === "reordered") return { kind: "passed" };
  if (stored.kind === "refused") return { kind: "refused", refusal: stored.refusal };
  if (stored.kind === "unchecked" && stored.routeAbsent) {
    return {
      kind: "passed",
      warning: `dispatch: warning: this Dispatch cannot check ${subject}: ${endedSentence(stored.failure)} ${uploadsUnchecked}`,
    };
  }
  return unasked(
    stored.failure,
    stored.kind === "unchecked"
      ? uploadsUnchecked
      : "The call refuses the upload until Dispatch answers."
  );
}

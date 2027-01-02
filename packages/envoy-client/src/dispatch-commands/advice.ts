import type { DocumentWriteAdvice, WriteAdvice } from "@legion/contracts";
import { SESSION_WRITES_SINCE_HUMAN_MAX } from "@legion/contracts";
import { cutText } from "@legion/contracts/text-cut";
import type { DispatchClient } from "../dispatch-http";
import { messageFor } from "../errors";

const triageAdviceShown = new Set<string>();

export function resetAdviceMemory(): void {
  triageAdviceShown.clear();
}

export function adviceMemory(): Set<string> {
  return triageAdviceShown;
}

export function handBackApprovalCommand(request: {
  owner: { kind: "issue" | "project"; key: string };
  artifactID: string;
  primary: boolean;
  verification: boolean;
  summaryVersion: number;
}): string {
  const owner =
    request.owner.kind === "project"
      ? `--project ${request.owner.key} --artifact ${request.artifactID}`
      : request.primary
        ? `--issue ${request.owner.key}`
        : `--issue ${request.owner.key} --artifact ${request.artifactID}`;
  const verification =
    request.owner.kind === "issue" && request.primary && request.verification
      ? " --include-verification"
      : "";
  return (
    `dispatch request-approval ${owner}${verification} ` +
    `--summary '<what changed since version ${request.summaryVersion}>'`
  );
}

export function movedApprovalClauses(
  documents: readonly { name: string; requested_version: number; version: number }[]
): string {
  return documents
    .map(
      (document) =>
        `${document.name} asked about version ${document.requested_version} and is now version ${document.version}`
    )
    .join("; ");
}

export function movedApprovalDocuments<
  Document extends { requested_version: number; version: number },
>(documents: readonly Document[]): Document[] {
  return documents.filter((document) => document.requested_version < document.version);
}

export function renderAdvice(
  tool: string,
  key: string,
  advice: WriteAdvice | DocumentWriteAdvice | undefined,
  opts: {
    isAskReply?: boolean;
    isPrimarySpec?: boolean;
    isPlan?: boolean;
    isVerification?: boolean;
    setsStatus?: boolean;
    replyToOwnAsk?: boolean;
    legionRunsIssue?: boolean;
  }
): string[] {
  if (advice === undefined) return [];

  const issueAdvice: WriteAdvice | undefined = "issue_status" in advice ? advice : undefined;
  const hasIssueAdvice = issueAdvice !== undefined;
  const openAsks = issueAdvice?.your_open_asks ?? undefined;
  const cadence = cadenceCount(tool, issueAdvice, opts.isAskReply);
  const lines: string[] = [];
  const unparsed = advice.unparsed_openers;
  if (
    unparsed !== undefined &&
    unparsed.count > 0 &&
    (tool === "dispatch_issue" || tool === "dispatch_artifact")
  ) {
    const quoted = (unparsed.examples ?? []).map((example) => JSON.stringify(example)).join(", ");
    const subject =
      unparsed.count === 1
        ? "1 typed-block opening in this document is text, not a block"
        : `${unparsed.count} typed-block openings in this document are text, not blocks`;
    lines.push(
      `${subject}: ${quoted}. An opening like \`:::ask{…}\` makes a block only as a line of its own, also after a list, quote or footnote marker, so as text it asks nobody. Mentioning the syntax on purpose? Put it in code. Run \`dispatch doc-edit --help\` for how to write one.`
    );
  }
  if (
    advice.decision_blocks === 0 &&
    opts.isPrimarySpec === true &&
    (tool === "dispatch_issue" || tool === "dispatch_artifact")
  ) {
    lines.push(
      "This spec holds no ask blocks. A person does not watch your chat. They see that you need them only through an open ask or a spec that waits for their approval. If the design needs a person's choice, add an ask block. If it does not, request approval with `dispatch request-approval`."
    );
  }

  if (
    issueAdvice?.issue_status === "triage" &&
    issueAdvice.legion_managed_status !== true &&
    tool !== "dispatch_issue" &&
    !(tool === "dispatch_issue_update" && opts.setsStatus === true) &&
    !triageAdviceShown.has(key)
  ) {
    triageAdviceShown.add(key);
    lines.push(
      `${key} is still in triage — nobody can see its development status. See the \`using-dispatch\` skill.`
    );
  }

  if (
    hasIssueAdvice &&
    openAsks !== undefined &&
    openAsks.length > 0 &&
    (tool === "dispatch_message" ||
      tool === "dispatch_doc_edit" ||
      tool === "dispatch_issue_update" ||
      tool === "dispatch_issue_blocker_add" ||
      tool === "dispatch_issue_blocker_remove" ||
      (tool === "dispatch_comment" && opts.replyToOwnAsk !== true))
  ) {
    const askCount = Math.min(openAsks.length, 2);
    for (let index = 0; index < askCount; index += 1) {
      const ask = openAsks[index];
      if (ask === undefined) break;
      lines.push(
        `You still have an open ask on ${key}: "${cutText(ask.question, 80)}" (${ask.id}). Still needed? See the \`using-dispatch\` skill.`
      );
    }
  }

  const movedApproval = advice.moved_approval_request;
  if (
    movedApproval !== undefined &&
    (tool === "dispatch_doc_edit" || tool === "dispatch_artifact")
  ) {
    const documents = movedApproval.documents ?? [];
    const moved = movedApprovalDocuments(documents);
    const movedOwner =
      movedApproval.issue !== undefined && movedApproval.issue !== ""
        ? ({ kind: "issue", key: movedApproval.issue } as const)
        : movedApproval.project !== undefined && movedApproval.project !== ""
          ? ({ kind: "project", key: movedApproval.project } as const)
          : undefined;
    const first = documents[0];
    const firstMoved = moved[0];
    if (
      moved.length > 0 &&
      movedOwner !== undefined &&
      first !== undefined &&
      firstMoved !== undefined
    ) {
      const command = handBackApprovalCommand({
        owner: movedOwner,
        artifactID: first.artifact_id,
        primary: first.primary,
        verification: documents.slice(1).some((document) => document.role === "verification"),
        summaryVersion: firstMoved.requested_version,
      });
      lines.push(
        `This write moved the open approval request (ask ${movedApproval.ask_id}): it waits on ` +
          "an agent now, not on the person, and nothing tells the person. " +
          `${movedApprovalClauses(moved)}. Once the human has agreed to every point in it, hand ` +
          `the same request back: ${command}. Not yours to hand back? Tell the issue's architect.`
      );
    }
  }

  for (const ask of advice.answered_asks_reverting ?? []) {
    lines.push(
      `This edit changed what the answered ask ${ask.id} asks: "${cutText(ask.question, 80)}". ` +
        "Dispatch writes back what the person answered when the document next settles, so this change does not last. A different question needs a new ask."
    );
  }

  const superseded = advice.superseded_approval;
  if (superseded !== undefined && (tool === "dispatch_doc_edit" || tool === "dispatch_artifact")) {
    const gates = Array.isArray(superseded.design_gates) ? superseded.design_gates : [];
    const carried = superseded.carries_version;
    const approvedText =
      typeof carried === "number" && carried !== superseded.approved_version
        ? `the text of version ${superseded.approved_version}, or of version ${carried}, which that approval carries forward,`
        : `the text of version ${superseded.approved_version}`;
    const opening = `Stored version ${superseded.version}, superseding version ${superseded.approved_version}, which ${superseded.approved_by} approved.`;
    const parts = [
      superseded.kind === "parent_owner"
        ? `${opening} That approval is the parent's architect naming the exact versions it covers, so restored text does not carry it: Dispatch carries it to a later version only over a changed check \`run\` or moved prose, where that is the whole change since the version it stands at. Version ${superseded.version} needs an approval of its own.`
        : `${opening} That approval is stale until someone approves version ${superseded.version} or a later write stores ${approvedText} again exactly, with the document still meeting its approval checks. Such a write carries this document's approval alone: another document of the same approval request does not carry with it.`,
    ];
    if (gates.length > 0) {
      const named = gates.map((gate) => `${gate.issue}, step ${gate.step}`).join("; ");
      parts.push(
        `A Legion design gate records this document, so every READY in ${gates.length === 1 ? "its" : "each"} tree is refused until that approval comes back: ${named}.`
      );
    }
    if (superseded.kind === "parent_owner") {
      const named =
        opts.isVerification === true
          ? `\`dispatch parent-approve --issue ${key} --verification-version ${superseded.version}\``
          : opts.isPrimarySpec === true
            ? `\`dispatch parent-approve --issue ${key} --spec-version ${superseded.version}\``
            : `\`dispatch parent-approve --issue ${key} --spec-version ${superseded.version}\` for the spec, or \`--verification-version ${superseded.version}\` for the Verification`;
      const divides =
        opts.isVerification === true
          ? ""
          : ` For each requirement added or changed since the last approved spec, add \`--divides-json\` with a map from the requirement's block ID to the link of the approved parent requirement it divides, such as \`--divides-json '{"<requirement-id>":"dispatch://<PARENT>/spec#b-<parent-requirement-id>"}'\`. Without that entry Dispatch records no approval and refuses with \`PARENT_APPROVAL_NEEDS_PERSON\`.`;
      parts.push(
        `That architect records it again with ${named}, naming every version the approval covers.${divides} A change the parent cannot cover, such as a check it can no longer read as strong, needs a person's approval instead: \`dispatch request-approval\`.`
      );
    } else {
      parts.push(
        opts.isPlan === true
          ? `A plan is approved by its plan review, and Dispatch refuses a request for a person's approval of a plan. Once a plan review approves version ${superseded.version}, record it with \`dispatch plan-approve --issue ${key} --version ${superseded.version}\`.`
          : "Meant to change the approved design? Request approval with `dispatch request-approval`. Meant a correction beside it? Tell the issue's architect, and keep the next one in a comment or in the plan."
      );
    }
    lines.push(parts.join(" "));
  }

  if (cadence !== undefined && opts.legionRunsIssue !== true) {
    const middle =
      cadence >= 6
        ? "Stop posting here until a human replies or your next check-in reminder comes. Then post what you held back."
        : "Progress ledger or scratchpad? If so, stop.";
    const sent = cadence === SESSION_WRITES_SINCE_HUMAN_MAX ? `${cadence} or more` : `${cadence}`;
    lines.push(
      `Posted. You've sent ${sent} messages on ${key} with no human response. ${middle} See the \`using-dispatch\` skill.`
    );
  }

  return lines;
}

function cadenceCount(
  tool: string,
  issueAdvice: WriteAdvice | undefined,
  isAskReply: boolean | undefined
): number | undefined {
  const count = issueAdvice?.session_writes_since_human;
  const posts =
    tool === "dispatch_message" ||
    tool === "dispatch_ask" ||
    (tool === "dispatch_comment" && isAskReply !== true);
  return posts && count !== undefined && count >= 3 ? count : undefined;
}

export async function legionRunsPostedIssue(
  client: DispatchClient,
  tool: string,
  issueKey: string | null,
  advice: WriteAdvice | DocumentWriteAdvice | undefined,
  isAskReply?: boolean
): Promise<boolean> {
  const issueAdvice = advice !== undefined && "issue_status" in advice ? advice : undefined;
  if (issueKey === null || cadenceCount(tool, issueAdvice, isAskReply) === undefined) return false;
  const answered = issueAdvice?.legion_managed_status;
  if (answered !== undefined) return answered;
  try {
    return await legionLabelOnChain(client, issueKey);
  } catch {
    return false;
  }
}

async function legionLabelOnChain(client: DispatchClient, key: string): Promise<boolean> {
  let issue = await client.getIssue(key, []);
  const project = issue.project;
  const read = new Set<string>();
  while (!(issue.labels ?? []).some((label) => /^legion$/i.test(label))) {
    read.add(issue.key);
    const parent = issue.parent ?? null;
    if (parent === null || read.has(parent)) return false;
    issue = await client.getIssue(parent, []);
    if (issue.project !== project) return false;
  }
  return true;
}

export async function otherAdviceLines(
  render: () => string[] | Promise<string[]>
): Promise<string[]> {
  try {
    return await render();
  } catch (error) {
    return [`Other advice could not be shown: ${messageFor(error)}`];
  }
}

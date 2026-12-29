import type { ArtifactBlock, AskWithTrees, EditOp, TextAsk } from "@legion/contracts";
import { askOpenerAttributes, askOpenerLines, askOpeners } from "@legion/contracts";
import { commandName } from "../dispatch-command";
import type { DispatchClient } from "../dispatch-http";
import {
  dispatchChildRef,
  dispatchIssueRef,
  documentLabel,
  parseDispatchRef,
} from "../dispatch-owner";
import type { ResolvedArtifact } from "./context";
import { liveTextAsks, openerAsks } from "./text-asks";

async function blockAsks(
  client: DispatchClient,
  resolved: ResolvedArtifact,
  state?: "all" | "open" | "answered"
): Promise<Array<AskWithTrees & { readonly block_id: string }>> {
  const asks = await (resolved.issue === undefined
    ? client.getArtifactAsks(resolved.artifact.id, state)
    : client.listIssueAsks(resolved.issue.key, state));
  return asks.filter(
    (ask): ask is AskWithTrees & { readonly block_id: string } =>
      typeof ask.block_id === "string" && ask.block_artifact?.id === resolved.artifact.id
  );
}

export interface OpenDecisionBlockRefusal {
  readonly call: string;
  // kept for one release: stored-ask-state
  readonly decidedBy: "live" | "version";
  readonly effect: string;
  readonly remedy: string;
}

export const OPEN_BLOCK_ASK_THE_HUMAN =
  "Tell the human which block is open and ask them to answer it or to waive it.";

const SETTLES_ON_ITS_OWN = "it settles into a version on its own in about two seconds";

export const OPEN_BLOCK_SETTLES = `Once it is answered, ${SETTLES_ON_ITS_OWN}.`;

export const OPEN_BLOCK_WAIVED =
  "If they waive it, close the block with dispatch resolve-ask (--kind resolved, their words as the --reason)";

export async function refuseOpenDecisionBlocks(
  client: DispatchClient,
  resolved: ResolvedArtifact,
  refusal: OpenDecisionBlockRefusal
): Promise<void> {
  const artifact = resolved.artifact;
  const latest = artifact.approval?.latest_version;
  if (latest === undefined || latest < 1 || artifact.approval?.state === "approved") return;
  const blocks = (await client.artifactBlocks(artifact.id)).filter((block) => block.type === "ask");
  if (blocks.length === 0) return;
  const [documentAsks, version] = await Promise.all([
    blockAsks(client, resolved),
    client.docRead(artifact.id, latest),
  ]);
  const asks = new Map(documentAsks.map((ask) => [ask.block_id, ask]));
  const openerLines = askOpenerLines(version.markdown);
  let live: Promise<{ readonly served: boolean; readonly asks: readonly TextAsk[] }> | undefined;
  const liveText = () =>
    (live ??= client.docRead(artifact.id).then((text) => ({
      // kept for one release: release-before-text
      served: text.asks !== undefined && text.asks !== null,
      asks: liveTextAsks(text),
    })));
  // kept for one release: release-before-text
  // kept for one release: stored-ask-state
  const stillOpen = (named: string, state: string): string =>
    state === "answered"
      ? `${named}, answered but still open in version ${latest}: ${SETTLES_ON_ITS_OWN}; wait for that version`
      : `${named}, ${state} but still open in version ${latest}: write the decision into the text with dispatch doc-edit, which writes a version that carries it`;
  const copySource = (
    copies: readonly TextAsk[]
  ): { readonly ref: string; readonly where: string } | undefined => {
    const sourceId = copies.map((copy) => copy.copied_from).find((value) => value !== undefined);
    const document = copies
      .map((copy) => copy.copied_from_document)
      .find((value) => value !== undefined);
    if (sourceId === undefined || document === undefined) return undefined;
    const source = parseDispatchRef(document);
    const where =
      source === null
        ? document
        : source.owner.kind === "project"
          ? documentLabel(source.owner.project, source.id)
          : `${source.owner.issue} ${source.id}`;
    const ref =
      source?.owner.kind === "issue"
        ? dispatchChildRef(dispatchIssueRef(source.owner.issue), "ask", sourceId)
        : dispatchChildRef(document, "ask", sourceId);
    return { ref, where };
  };
  const openCopy = (named: string, copies: readonly TextAsk[]): string => {
    const source = copySource(copies);
    if (source === undefined) return `${named}, whose ask Dispatch has not opened yet`;
    return `${named}, a copy of ask ${source.ref}, which is open on ${source.where}: answer it there`;
  };
  // kept for one release: release-before-text
  // kept for one release: stored-ask-state
  const sources = new Map<string, Promise<AskWithTrees>>();
  // kept for one release: release-before-text
  // kept for one release: stored-ask-state
  const withSourceAnswer = async (copy: TextAsk): Promise<TextAsk> => {
    const id = copy.copied_from;
    if (id === undefined) return { block_id: copy.block_id };
    let read = sources.get(id);
    if (read === undefined) {
      read = client.getAsk(id).then((source) => source.ask);
      sources.set(id, read);
    }
    const source = await read;
    const state = source.state;
    const document = copy.copied_from_document;
    const answeredBy = source.answer?.user || undefined;
    const answeredAt = source.answer?.at;
    return {
      block_id: copy.block_id,
      copied_from: id,
      ...(document === undefined ? {} : { copied_from_document: document }),
      ...(state === "open" || state === "answered" || state === "resolved" ? { state } : {}),
      ...(answeredBy === undefined ? {} : { answered_by: answeredBy }),
      ...(answeredAt === undefined ? {} : { answered_at: answeredAt }),
    };
  };
  const judged = async (block: ArtifactBlock): Promise<string | undefined> => {
    const ask = asks.get(block.id);
    const named =
      ask === undefined
        ? `block ${block.id}`
        : `${JSON.stringify(ask.question)} (block ${block.id}, ask ${ask.id})`;
    const openers = askOpeners(openerLines, block.id);
    // kept for one release: release-before-text
    // kept for one release: stored-ask-state
    const recorded = openers.map((line) => askOpenerAttributes(line));
    // kept for one release: release-before-text
    // kept for one release: stored-ask-state
    const states = recorded.map((attributes) => attributes?.state);
    if (states.length === 0) return `${named}, which version ${latest} does not hold yet`;
    // kept for one release: release-before-text
    const recordsOpen = states.includes("open");
    // kept for one release: release-before-text
    // kept for one release: stored-ask-state
    const recordsSettled = !recordsOpen && states.every((state) => state !== undefined);
    // kept for one release: stored-ask-state
    const recordsAnswer = (answeredBy: string | undefined, answeredAt: string | undefined) =>
      recorded.every((attributes) => {
        const at = attributes?.answered_at;
        return (
          attributes?.answered_by === answeredBy &&
          (at === answeredAt ||
            (at !== undefined &&
              answeredAt !== undefined &&
              Date.parse(at) === Date.parse(answeredAt)))
        );
      });
    if (ask !== undefined) {
      const open = ask.state === "open";
      // kept for one release: stored-ask-state
      if (refusal.decidedBy === "version") {
        if (open) return named;
        const holdsTheAnswer =
          ask.state !== "answered" || recordsAnswer(ask.answer?.user || undefined, ask.answer?.at);
        return recordsSettled && holdsTheAnswer ? undefined : stillOpen(named, ask.state);
      }
      // kept for one release: release-before-text
      if ((!recordsOpen && !recordsSettled) || recordsOpen === open || (await liveText()).served) {
        return open ? named : undefined;
      }
      // kept for one release: release-before-text
      return recordsOpen ? stillOpen(named, ask.state) : undefined;
    }
    const text = await liveText();
    // kept for one release: stored-ask-state
    if (refusal.decidedBy === "live") {
      // kept for one release: release-before-text
      if (!text.served && recordsSettled) return undefined;
      // kept for one release: release-before-text
      if (!text.served && recordsOpen) return openCopy(named, openerAsks(openers));
    }
    const live = text.asks.filter((copy) => copy.block_id === block.id);
    // kept for one release: release-before-text
    // kept for one release: stored-ask-state
    const copies =
      !text.served && refusal.decidedBy === "version"
        ? await Promise.all(live.map(withSourceAnswer))
        : live;
    const settled =
      copies.length > 0 &&
      copies.every((copy) => copy.state !== undefined && copy.state !== "open");
    if (!settled) return openCopy(named, copies);
    // kept for one release: stored-ask-state
    if (refusal.decidedBy === "version") {
      const unrecorded = copies.find(
        (copy) =>
          !recordsSettled ||
          (copy.state === "answered" && !recordsAnswer(copy.answered_by, copy.answered_at))
      )?.state;
      if (unrecorded !== undefined) {
        const source = copySource(copies);
        const what =
          source === undefined ? named : `${named}, a copy of ask ${source.ref} on ${source.where}`;
        return stillOpen(what, unrecorded);
      }
    }
    return undefined;
  };
  const open: string[] = [];
  for (const block of blocks) {
    const line = await judged(block);
    if (line !== undefined) open.push(line);
  }
  if (open.length === 0) return;
  const count = open.length === 1 ? "1 open ask block" : `${open.length} open ask blocks`;
  throw new Error(
    [
      `${refusal.call} was not called: ${artifact.name} (version ${latest}) has ${count}. ${refusal.effect}`,
      ...open.map((line) => `- ${line}`),
      refusal.remedy,
    ].join("\n")
  );
}

export async function refuseRemovingOpenDecisionBlocks(
  client: DispatchClient,
  tool: string,
  resolved: ResolvedArtifact,
  ops: readonly EditOp[]
): Promise<void> {
  const removing = ops.filter(
    (operation) =>
      operation.block !== undefined &&
      (operation.op === "delete" || (operation.op === "retype" && operation.type !== "ask"))
  );
  if (removing.length === 0) return;
  const artifact = resolved.artifact;
  const blocks = await client.artifactBlocks(artifact.id);
  const askBlocks = blocks.filter((block) => block.type === "ask");
  const removed = new Set<string>();
  for (const operation of removing) {
    const target = blocks.find((block) => block.id === operation.block);
    if (target === undefined) continue;
    for (const block of askBlocks) {
      if (
        block.id === target.id ||
        (operation.op === "delete" && block.from >= target.from && block.to <= target.to)
      ) {
        removed.add(block.id);
      }
    }
  }
  if (removed.size === 0) return;
  const asks = await blockAsks(client, resolved, "open");
  const open = asks.filter((ask) => removed.has(ask.block_id));
  if (open.length === 0) return;
  const [what, question] =
    open.length === 1
      ? ["an ask block whose ask is", "question"]
      : [`${open.length} ask blocks whose asks are`, "questions"];
  throw new Error(
    [
      `dispatch ${commandName(tool)} was not called: it would remove ${what} still open, and the human's ${question} would leave their Inbox unanswered.`,
      ...open.map(
        (ask) => `- ${JSON.stringify(ask.question)} (block ${ask.block_id}, ask ${ask.id})`
      ),
      "An answered ask block stays in its document for a credential without the person scope: a removal or retype of one is refused 409 ANSWERED_ASK_KEPT. With the person scope, Dispatch takes the removal and records it under that person. A resolved ask's block any caller may remove. While an ask is open, reword its block with replace, relocate it with move, or change its question, options, urgency or multiple with dispatch edit-ask if you asked it; each keeps it.",
    ].join("\n")
  );
}

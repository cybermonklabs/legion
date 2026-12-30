import { parseBlockPointerValue } from "@legion/contracts/dispatch-block-ref";
import { referenceSpans } from "@legion/contracts/reference-spans";

import { primarySpec, roleDocument } from "../../api/issue-cache";
import type {
  Actor,
  ArtifactBlock,
  Ask,
  DecisionEntry,
  DisplayTree,
  IssueChild,
} from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import { decisionContent, decisionDocumentId } from "../decision-card/change-anchor";
import { isDecisionEntry, personDecisionAsk } from "../issue/decision-entries";
import { deletedLineText, type PostDeletion, postDeletion } from "../refs/post-marks";
import { buildDispatchReference, issueOrDocumentTitle, parseNodeReference } from "../refs/routes";
import { documentSourceOf, type TextSource, textSourceOf } from "../refs/text-references";
import { historyIds } from "./agents-only";
import { checkFacts, resultFacts } from "./check-node-facts";
import {
  type ChangeComment,
  decisionChangeComments,
  decisionChanges,
  inReviewList,
} from "./decision-review";
import type { HistoryTurn } from "./history-model";
import { artifactsBySlug } from "./issue-artifacts";
import type {
  IssueTreeReads,
  NodeAnswer,
  NodeChip,
  NodeCounts,
  NodeFact,
  NodeOption,
  TreeAsk,
} from "./issue-tree";
import {
  type AskState,
  blockAttributeLabel,
  coverageGapKind,
  type DecisionState,
  type GapKind,
  NODE_STATE_WORDS,
  NODE_TYPES,
  type NodeState,
  type NodeType,
} from "./page-words";
import { blockNodeId, checkStanding, coverageStatements } from "./statement-rules";
import { ACTOR, documentReading, type TreeContext } from "./target-naming";

export interface Draft {
  at?: string;
  author?: Actor;
  answer?: NodeAnswer;
  chips: NodeChip[];
  counts?: NodeCounts;
  decisionBlock?: true;
  deletedAt?: string;
  deletedBy?: Actor;
  editedAt?: string;
  facts: NodeFact[];
  gaps: GapKind[];
  readonly id: string;
  child?: IssueChild;
  keptBy?: Actor;
  multiple?: true;
  options?: NodeOption[];
  order: number;
  parents: string[];
  pointers: Readonly<Record<string, readonly string[]>>;
  question: boolean;
  reference?: string;
  replaced: boolean;
  source?: TextSource;
  state?: NodeState;
  statement?: true;
  text: string;
  tree?: DisplayTree;
  type: NodeType;
  unsure?: true;
  waiting: boolean;
}

export const ROOT_ORDER = {
  block: 0,
  child: 3000,
  conversation: 4000,
  decision: 1000,
  requirement: 2000,
} as const;

export function treeDrafts(reads: IssueTreeReads, context: TreeContext): Map<string, Draft> {
  const drafts = new Map<string, Draft>();
  addDocumentBlocks(drafts, reads, context);
  addChildren(drafts, reads);
  const asks = addAsks(drafts, reads, context);
  const placed = decisionChangeComments(
    reads.decisions,
    reads.comments,
    reads.issue,
    reads.documents
  );
  const changes = decisionChanges(
    reads.decisions,
    reads.comments,
    reads.issue,
    reads.documents,
    placed
  );
  addTurns(drafts, reads, context, asks, placed);
  orderConversation(drafts);
  addDecisions(drafts, reads, context, asks, changes);
  addReadingParents(drafts, reads, context, asks);
  addRequirements(drafts, reads, context, asks);
  addChecks(drafts, reads, context);
  servePlacements(drafts, reads, context);
  addDocumentChips(drafts, reads, context);
  return drafts;
}

function orderConversation(drafts: Map<string, Draft>): void {
  const conversation = [...drafts.values()].filter(
    (draft) => draft.order >= ROOT_ORDER.conversation
  );
  conversation.sort(
    (one, other) =>
      compareTimestamps(one.at ?? "", other.at ?? "") || one.id.localeCompare(other.id)
  );
  conversation.forEach((draft, index) => {
    draft.order = ROOT_ORDER.conversation + index;
  });
}

function addDocumentChips(
  drafts: Map<string, Draft>,
  reads: IssueTreeReads,
  context: TreeContext
): void {
  const bySlug = artifactsBySlug(reads.issue);
  if (bySlug.size === 0) return;
  for (const draft of drafts.values()) {
    const source = draft.reference === undefined ? "" : context.excerptOf(draft.reference);
    for (const span of [
      ...referenceSpans(draft.text, "dispatch://"),
      ...referenceSpans(source, "dispatch://"),
    ]) {
      const route = parseNodeReference(span.value);
      if (route === undefined || !("key" in route) || route.key !== context.key) continue;
      if ("block" in route && route.block !== undefined) continue;
      const slug =
        route.kind === "artifact" ? route.slug : route.kind === "spec" ? context.specSlug : "";
      const artifact = bySlug.get(slug);
      if (artifact === undefined) continue;
      const address = { key: context.key, kind: "artifact", slug } as const;
      const ref = buildDispatchReference(address);
      if (draft.chips.some((chip) => chip.ref === ref)) continue;
      draft.chips = [
        ...draft.chips,
        {
          answered: true,
          gone: false,
          reading: documentReading(
            reads.issue,
            artifact,
            issueOrDocumentTitle(address, reads.issue, artifact)
          ),
          ref,
        },
      ];
    }
  }
}

function documentRanks(reads: IssueTreeReads): ReadonlyMap<string, number> {
  const specId = primarySpec(reads.issue)?.id;
  const ranks = new Map<string, number>();
  (reads.issue.artifacts ?? []).forEach((artifact, index) => {
    ranks.set(artifact.id, artifact.id === specId ? 0 : index + 1);
  });
  return ranks;
}

function add(drafts: Map<string, Draft>, draft: Draft): Draft {
  drafts.set(draft.id, draft);
  return draft;
}

function blank(id: string, type: NodeType, order: number): Draft {
  return {
    chips: [],
    facts: [],
    gaps: [],
    id,
    order,
    parents: [],
    pointers: {},
    question: false,
    replaced: false,
    text: "",
    type,
    waiting: false,
  };
}

function addDocumentBlocks(
  drafts: Map<string, Draft>,
  reads: IssueTreeReads,
  context: TreeContext
): void {
  const types: readonly string[] = NODE_TYPES;
  const ranks = documentRanks(reads);
  const specId = primarySpec(reads.issue)?.id;
  const verificationId = roleDocument(reads.issue, "verification")?.id;
  for (const document of reads.documents ?? []) {
    const slug = context.slugOf(document.artifactId);
    if (slug === undefined) continue;
    const rank = ranks.get(document.artifactId) ?? 0;
    document.blocks.forEach((block, index) => {
      if (!types.includes(block.type)) return;
      const reference = buildDispatchReference({
        block: { id: block.id },
        key: context.key,
        kind: "artifact",
        slug,
      });
      const pointers: Record<string, readonly string[]> = {};
      for (const attribute of block.attributes ?? []) {
        if (attribute.kind === "block[]" && typeof attribute.value === "string") {
          pointers[attribute.name] =
            parseBlockPointerValue(attribute.value, {
              type: block.type,
              attribute: attribute.name,
              attrs: undefined,
              issueTreeCreatableSince: undefined,
            }) ?? [];
        }
      }
      const order = ROOT_ORDER.block + rank + index / document.blocks.length;
      const draft = add(drafts, blank(blockNodeId(slug, block.id), block.type as NodeType, order));
      draft.pointers = pointers;
      draft.reference = reference;
      draft.text = context.excerptOf(reference);
      const tree = context.treeOf(reference);
      if (tree !== undefined) {
        draft.tree = tree;
        draft.source = documentSourceOf(document.artifactId, context.key);
      }
      if (block.type === "decision") draft.decisionBlock = true;
      if (block.type === "requirement" && document.artifactId === specId) draft.statement = true;
      if (block.type === "check" && document.artifactId === verificationId) {
        draft.state = "no-result";
      }
      if (block.type === "ask") draft.state = "open";
      if (block.type === "reading") {
        const holder = holderOf(document.blocks, block);
        if (holder !== undefined) draft.parents = [blockNodeId(slug, holder.id)];
      }
    });
  }
}

function holderOf(
  blocks: readonly ArtifactBlock[],
  block: ArtifactBlock
): ArtifactBlock | undefined {
  let holder: ArtifactBlock | undefined;
  for (const one of blocks) {
    if (one.id === block.id || (one.type !== "ask" && one.type !== "decision")) continue;
    if (one.from > block.from || block.to > one.to) continue;
    if (holder === undefined || one.from >= holder.from) holder = one;
  }
  return holder;
}

function addChildren(drafts: Map<string, Draft>, reads: IssueTreeReads): void {
  const children = reads.issue.children ?? [];
  children.forEach((child, index) => {
    const order = ROOT_ORDER.child + index / children.length;
    const draft = add(drafts, blank(child.key, "child_issue", order));
    draft.child = child;
    draft.text = child.title;
  });
}

function addAsks(
  drafts: Map<string, Draft>,
  reads: IssueTreeReads,
  context: TreeContext
): ReadonlyMap<string, string> {
  const asks = new Map<string, TreeAsk>();
  for (const ask of [...(reads.issue.open_asks ?? []), ...(reads.asks ?? [])]) {
    if (ask.kind === "question") asks.set(ask.id, ask);
  }
  const placed = new Map<string, string>();
  for (const ask of asks.values()) {
    const slug = ask.block_artifact?.slug ?? context.slugOf(ask.artifact_id ?? "");
    const block = ask.block_id ?? undefined;
    const id = slug !== undefined && block !== undefined ? blockNodeId(slug, block) : ask.id;
    const draft = drafts.get(id) ?? add(drafts, blank(id, "ask", ROOT_ORDER.conversation));
    placed.set(ask.id, id);
    draft.at = ask.created_at;
    draft.author = ask.author;
    if (ask.answer !== null) draft.answer = answerOf(ask.answer);
    if ((ask.options ?? []).length > 0) {
      draft.options = (ask.options ?? []).map((option) => ({
        ...(option.description === undefined || option.description === ""
          ? {}
          : {
              description: option.description,
              ...(option.description_tree === undefined
                ? {}
                : { descriptionTree: option.description_tree }),
            }),
        label: option.label,
        ...(option.label_tree === undefined ? {} : { labelTree: option.label_tree }),
      }));
    }
    if (ask.multiple) draft.multiple = true;
    draft.reference = buildDispatchReference({ id: ask.id, key: context.key, kind: "ask" });
    draft.source = textSourceOf("ask", ask.id, context.key, ask.question_document);
    draft.state = askState(ask);
    draft.text = ask.question;
    draft.tree = ask.question_tree;
    draft.question = ask.state === "open";
    draft.waiting =
      ask.state === "open" &&
      ask.waiting_on === "human" &&
      context.viewer !== undefined &&
      ask.waiting_on_person === context.viewer;
  }
  return placed;
}

function answerOf(answer: NonNullable<TreeAsk["answer"]>): NodeAnswer {
  return {
    at: answer.at,
    by: { id: answer.user, kind: "user", ...(answer.act === undefined ? {} : { act: answer.act }) },
    selected: answer.selected ?? [],
    ...(answer.selected_trees === undefined ? {} : { selectedTrees: answer.selected_trees }),
    text: answer.text ?? "",
    ...(answer.text_tree === undefined ? {} : { textTree: answer.text_tree }),
  };
}

export function askState(ask: Ask): AskState | undefined {
  const words: Readonly<Record<string, string | undefined>> = NODE_STATE_WORDS.ask;
  const token =
    ask.state === "resolved" && ask.resolution !== undefined ? ask.resolution.kind : ask.state;
  return words[token] === undefined ? undefined : (token as AskState);
}

interface Turn extends HistoryTurn {
  readonly replyTo: string | null;
}

function deletedPostLine(deleted: PostDeletion): string {
  return `${deletedLineText(deleted, ACTOR)} · ${deleted.at}`;
}

function addTurns(
  drafts: Map<string, Draft>,
  reads: IssueTreeReads,
  context: TreeContext,
  asks: ReadonlyMap<string, string>,
  changeOf: ReadonlyMap<string, string>
): void {
  const history = historyIds(reads.comments, reads.messages, [
    ...(reads.issue.open_asks ?? []),
    ...(reads.asks ?? []),
  ]);
  const turns: Turn[] = [
    ...(reads.comments ?? []).map((comment) => ({
      at: comment.created_at,
      author: comment.author,
      body: comment.body,
      bodyTree: comment.body_tree,
      deleted: postDeletion(comment),
      editedAt: comment.edited_at,
      id: comment.id,
      kind: "comment" as const,
      questionDocument: comment.question_document,
      replyTo:
        comment.answers ??
        comment.reply_to ??
        (comment.ask_id === null
          ? (context.nodeIdOf(changeOf.get(comment.id) ?? "") ?? null)
          : (asks.get(comment.ask_id) ?? comment.ask_id)),
    })),
    ...(reads.messages ?? [])
      .flatMap((thread) => [thread.message, ...(thread.replies ?? [])])
      .map((message) => ({
        at: message.created_at,
        author: message.author,
        body: message.body,
        bodyTree: message.body_tree,
        deleted: postDeletion(message),
        editedAt: message.edited_at,
        id: message.id,
        kind: "message" as const,
        questionDocument: message.question_document,
        replyTo: message.in_reply_to,
      })),
  ].filter((turn) => !history.has(turn.id));
  for (const turn of turns) {
    const draft = add(drafts, blank(turn.id, turn.kind, ROOT_ORDER.conversation));
    draft.at = turn.at;
    draft.author = turn.author;
    draft.parents = turn.replyTo === null ? [] : [turn.replyTo];
    draft.reference = buildDispatchReference({ id: turn.id, key: context.key, kind: turn.kind });
    draft.source = textSourceOf(turn.kind, turn.id, context.key, turn.questionDocument);
    if (turn.deleted === null) {
      draft.text = turn.body;
      draft.tree = turn.bodyTree;
      if (turn.editedAt !== null) draft.editedAt = turn.editedAt;
    } else {
      draft.deletedAt = turn.deleted.at;
      if (turn.deleted.by !== null) draft.deletedBy = turn.deleted.by;
      draft.text = deletedPostLine(turn.deleted);
    }
  }
}

function addDecisions(
  drafts: Map<string, Draft>,
  reads: IssueTreeReads,
  context: TreeContext,
  asks: ReadonlyMap<string, string>,
  changes: ReadonlyMap<string, ChangeComment>
): void {
  const isCoverageStatement = coverageStatements(reads.issue, reads.coverage);
  (reads.decisions?.entries ?? []).filter(isDecisionEntry).forEach((decision, index) => {
    const id = decisionNodeId(decision, context, asks);
    if (id === undefined) return;
    const linked = new Map<string, NodeChip>();
    for (const link of decision.shaped ?? []) {
      const ref = link.to.ref;
      if (ref === undefined) continue;
      const stale = link.stale || linked.get(ref)?.stale === true;
      linked.set(ref, { ...context.chipOf(ref), stale });
    }
    if (decision.kind === "person") {
      const ask = drafts.get(id);
      if (ask === undefined) return;
      const chips = new Map(ask.chips.map((chip) => [chip.ref, chip]));
      for (const [ref, chip] of linked) {
        chips.set(ref, { ...chip, stale: chip.stale || chips.get(ref)?.stale === true });
      }
      ask.chips = [...chips.values()];
      return;
    }
    const held = drafts.get(id);
    const draft = add(drafts, blank(id, "decision", ROOT_ORDER.decision + index));
    const answers = decision.from_ask ?? [];
    draft.chips = [
      ...linked.values(),
      ...[...new Set(answers)]
        .filter((ask) => !asks.has(ask))
        .map((ask) =>
          context.chipOf(buildDispatchReference({ id: ask, key: context.key, kind: "ask" }))
        ),
    ];
    draft.parents = answers.flatMap((ask) => {
      const parent = asks.get(ask);
      return parent === undefined ? [] : [parent];
    });
    if (decision.changed_at !== null) draft.at = decision.changed_at;
    const decider = deciderOf(decision.decided_by);
    if (decider !== undefined) draft.author = decider;
    draft.pointers = held?.pointers ?? {};
    draft.reference = decision.ref;
    draft.replaced = decision.replaced;
    const own = decisionContent(decision);
    draft.source = documentSourceOf(decisionDocumentId(reads.issue, decision), context.key);
    draft.text = own.text;
    draft.tree = own.tree;
    if (own.decisionBlock === true) draft.decisionBlock = true;
    draft.state = decisionState(decision, changes.has(decision.ref));
    draft.waiting =
      context.viewer !== undefined &&
      inReviewList(decision, isCoverageStatement, changes.has(decision.ref));
    if (decision.kept !== null && !decision.waiting_review) {
      draft.keptBy = { id: decision.kept.kept_by, kind: "user" };
    }
    if (decision.uncertainty === "high") draft.unsure = true;
  });
}

function decisionNodeId(
  decision: Pick<DecisionEntry, "from_ask" | "kind" | "node" | "ref">,
  context: TreeContext,
  asks: ReadonlyMap<string, string>
): string | undefined {
  if (decision.kind !== "person") return context.nodeIdOf(decision.ref);
  const ask = personDecisionAsk(decision);
  return ask === undefined ? undefined : asks.get(ask);
}

export function deciderOf(node: DecisionEntry["decided_by"]): Actor | undefined {
  if (node === null) return undefined;
  if (node.kind === "session") {
    return node.title === undefined
      ? { id: node.id, kind: "session" }
      : { id: node.id, kind: "session", origin: { session_title: node.title } };
  }
  return node.kind === "person" ? { id: node.id, kind: "user" } : undefined;
}

function addReadingParents(
  drafts: Map<string, Draft>,
  reads: IssueTreeReads,
  context: TreeContext,
  asks: ReadonlyMap<string, string>
): void {
  for (const entry of reads.decisions?.entries ?? []) {
    const holder =
      entry.node.kind === "ask" ? asks.get(entry.node.id) : context.nodeIdOf(entry.ref);
    if (holder === undefined || !drafts.has(holder)) continue;
    for (const reading of entry.readings ?? []) {
      const slug = reading.artifact_id === null ? undefined : context.slugOf(reading.artifact_id);
      const draft =
        slug === undefined ? undefined : drafts.get(blockNodeId(slug, reading.block_id));
      if (draft?.type === "reading") draft.parents = [holder];
    }
  }
}

function decisionState(
  decision: Pick<DecisionEntry, "kept" | "replaced" | "waiting_review">,
  changed: boolean
): DecisionState | undefined {
  if (decision.replaced) return "replaced";
  if (changed) return "change_requested";
  if (decision.waiting_review) return "waiting_review";
  return decision.kept === null ? undefined : "kept";
}

function addRequirements(
  drafts: Map<string, Draft>,
  reads: IssueTreeReads,
  context: TreeContext,
  asks: ReadonlyMap<string, string>
): void {
  const shapers = new Map<string, Set<string>>();
  for (const decision of (reads.decisions?.entries ?? []).filter(isDecisionEntry)) {
    const shaper = decisionNodeId(decision, context, asks);
    if (shaper === undefined) continue;
    for (const link of decision.shaped ?? []) {
      const shaped = link.to.ref === undefined ? undefined : context.nodeIdOf(link.to.ref);
      if (shaped === undefined) continue;
      const held = shapers.get(shaped);
      if (held === undefined) shapers.set(shaped, new Set([shaper]));
      else held.add(shaper);
    }
  }
  const specId = primarySpec(reads.issue)?.id;
  (reads.coverage?.requirements ?? []).forEach((requirement, index) => {
    const id = blockNodeId(context.specSlug, requirement.block_id);
    const held = drafts.get(id);
    const origin = context.nodeIdOf(held?.pointers.from?.[0] ?? "");
    const draft = add(drafts, blank(id, "requirement", ROOT_ORDER.requirement + index));
    draft.chips = held?.chips ?? [];
    draft.counts = { checks: requirement.checks, planTasks: requirement.plan_tasks };
    draft.gaps = requirementGaps(requirement.gaps ?? [], origin, shapers.get(id));
    draft.parents = origin === undefined || drafts.get(origin)?.type === "decision" ? [] : [origin];
    draft.pointers = held?.pointers ?? {};
    draft.reference = requirement.ref;
    draft.statement = true;
    draft.text = requirement.text;
    const tree = requirement.text_tree ?? held?.tree;
    if (tree !== undefined) {
      draft.tree = tree;
      draft.source = held?.source ?? documentSourceOf(specId, context.key);
    }
  });
}

function requirementGaps(
  coverage: readonly string[],
  origin: string | undefined,
  shapers: ReadonlySet<string> | undefined
): GapKind[] {
  const gaps = coverage.flatMap((line): GapKind[] => {
    const kind = coverageGapKind(line);
    return kind === undefined ? [] : [kind];
  });
  if (origin !== undefined && [...(shapers ?? [])].some((shaper) => shaper !== origin)) {
    gaps.push("shaped_disagreement");
  }
  return gaps;
}

function addChecks(drafts: Map<string, Draft>, reads: IssueTreeReads, context: TreeContext): void {
  for (const check of reads.results?.checks ?? []) {
    const slug = context.slugOf(check.artifact_id);
    if (slug === undefined) continue;
    const id = blockNodeId(slug, check.block_id);
    const held = drafts.get(id);
    const draft = add(drafts, blank(id, "check", held?.order ?? ROOT_ORDER.block));
    draft.facts = checkFacts(check);
    draft.parents = held?.parents ?? [];
    draft.pointers = held?.pointers ?? {};
    draft.reference = check.ref;
    draft.state = checkStanding(check).state;
    draft.text = check.text;
    const tree = check.text_tree ?? held?.tree;
    if (tree !== undefined) {
      draft.tree = tree;
      draft.source = held?.source ?? documentSourceOf(check.artifact_id, context.key);
    }
    (check.results ?? []).forEach((result, index) => {
      const row = add(drafts, blank(result.id, "result", index));
      row.at = result.created_at;
      row.author = result.actor;
      row.facts = resultFacts(result);
      row.parents = [id];
      row.text = result.observed;
      if (result.observed_tree !== undefined) row.tree = result.observed_tree;
    });
  }
}

function servePlacements(
  drafts: Map<string, Draft>,
  reads: IssueTreeReads,
  context: TreeContext
): void {
  const heldDocuments = new Set<string>();
  const heldBlocks = new Map<string, string>();
  for (const document of reads.documents ?? []) {
    const slug = context.slugOf(document.artifactId);
    if (slug === undefined || document.blocks.length === 0) continue;
    heldDocuments.add(slug);
    for (const block of document.blocks)
      heldBlocks.set(blockNodeId(slug, block.id), document.artifactId);
  }
  const namesNoStatement = (reference: string, id: string | undefined): boolean => {
    if (id === undefined) return false;
    const target = drafts.get(id);
    if (target !== undefined) return target.statement !== true;
    const route = parseNodeReference(reference);
    const slug =
      route?.kind === "spec" ? context.specSlug : route?.kind === "artifact" ? route.slug : "";
    return heldDocuments.has(slug);
  };
  for (const draft of drafts.values()) {
    if (draft.type !== "check" && draft.type !== "plan_task") continue;
    const cited = draft.pointers.serves ?? [];
    const named = cited.map(context.nodeIdOf);
    const serves = named.filter(
      (id): id is string => id !== undefined && drafts.get(id)?.statement === true
    );
    if (serves.length > 0) draft.parents = serves;
    if (cited.some((reference, at) => namesNoStatement(reference, named[at]))) {
      draft.gaps = [...draft.gaps, "serves_not_requirement"];
    }
    if (
      draft.type === "check" &&
      draft.state !== undefined &&
      cited.length === 0 &&
      heldBlocks.has(draft.id)
    ) {
      draft.gaps = [...draft.gaps, "serves_nothing"];
    }
    if (
      draft.type === "plan_task" &&
      cited.length === 0 &&
      (draft.pointers.attempts ?? []).length === 0
    ) {
      draft.gaps = [...draft.gaps, "nobody_asked"];
    }
    const needs = draft.pointers.needs;
    if (needs === undefined || needs.length === 0) continue;
    const artifactId = draft.type === "plan_task" ? heldBlocks.get(draft.id) : undefined;
    const localTask =
      artifactId === undefined
        ? undefined
        : (reference: string) => {
            const id = context.nodeIdOf(reference);
            return id !== undefined &&
              heldBlocks.get(id) === artifactId &&
              drafts.get(id)?.type === "plan_task"
              ? id
              : undefined;
          };
    draft.chips = [...draft.chips, ...needsChips(needs, context, localTask)];
  }
}

function needsChips(
  needs: readonly string[],
  context: TreeContext,
  localTask: ((reference: string) => string | undefined) | undefined
): NodeChip[] {
  const needed = new Map<string, { pinned: boolean; reference: string; localNeedId?: string }>();
  for (const reference of needs) {
    const { pinned, target } = pinDropped(reference);
    const localNeedId = localTask?.(reference);
    const key = localNeedId === undefined ? `ref:${target}` : `task:${localNeedId}`;
    const held = needed.get(key);
    if (held === undefined || (held.pinned && !pinned)) {
      needed.set(key, { pinned, reference, ...(localNeedId === undefined ? {} : { localNeedId }) });
    }
  }
  return [...needed.values()].map(({ reference, localNeedId }) => ({
    ...context.chipOf(reference),
    label: blockAttributeLabel("needs"),
    ...(localNeedId === undefined ? {} : { localNeedId }),
  }));
}

function pinDropped(reference: string): { readonly pinned: boolean; readonly target: string } {
  const route = parseNodeReference(reference);
  if (route === undefined) return { pinned: false, target: reference };
  const block = "block" in route ? route.block : undefined;
  const version = "version" in route ? route.version : undefined;
  return {
    pinned: block?.pin !== undefined || version !== undefined,
    target: buildDispatchReference({
      ...route,
      ...(block === undefined ? {} : { block: { id: block.id } }),
      ...(version === undefined ? {} : { version: undefined }),
    }),
  };
}

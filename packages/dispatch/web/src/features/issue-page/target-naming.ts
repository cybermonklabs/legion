import type { Artifact, DisplayTree, IssueDetails, ReferenceTarget } from "@legion/contracts";
import { artifactAtAddress, primarySpec, roleDocument } from "../../api/issue-cache";
import { storedReading } from "../decision-card/stored-reading";
import { type AgentText, actorLabelText } from "../refs/AgentName";
import { blockStatement } from "../refs/block-reference";
import { blockHead, headRefs } from "../refs/head-refs";
import { type CitedPost, citesPost } from "../refs/post-citation";
import { deletedLineText, type PostDeletion, postDeletion } from "../refs/post-marks";
import type { PublishedReferences, ReferenceNameReading } from "../refs/reference-names";
import { buildDispatchReference, issueOrDocumentTitle, parseNodeReference } from "../refs/routes";
import { EMPTY_CUT, WHOLE_TEXT } from "../refs/task-comments";
import { firstWordedBlock } from "../refs/tree-fragment";
import type { IssueTreeReads, NodeChip } from "./issue-tree";
import { NODE_TYPE_NAMES, NODE_TYPES, type NodeType, PRESET_NAMES } from "./page-words";
import { blockNodeId, nodeIdOf, titleReading } from "./statement-rules";

export const ACTOR: Pick<AgentText, "label"> = { label: actorLabelText };

const QUESTION_NAME_CHARACTERS = 240;

export interface TreeContext {
  readonly chipOf: (reference: string) => NodeChip;
  readonly excerptOf: (reference: string) => string;
  readonly key: string;
  readonly nodeIdOf: (reference: string) => string | undefined;
  readonly specSlug: string;
  readonly slugOf: (artifactId: string) => string | undefined;
  readonly treeOf: (reference: string) => DisplayTree | undefined;
  readonly viewer: string | undefined;
}

export function treeContext(reads: IssueTreeReads): TreeContext {
  const key = reads.issue.key;
  const artifacts = reads.issue.artifacts ?? [];
  const slugs = new Map(artifacts.map((artifact) => [artifact.id, artifact.slug]));
  const spec = primarySpec(reads.issue);
  const specSlug = spec?.slug ?? "";
  const names = new Map((reads.targets ?? []).map((target) => [target.ref, target]));
  const types: readonly string[] = NODE_TYPES;
  const kinds = new Map<string, NodeType>();
  for (const document of reads.documents ?? []) {
    const slug = slugs.get(document.artifactId);
    if (slug === undefined) continue;
    for (const block of document.blocks) {
      if (types.includes(block.type)) {
        kinds.set(blockNodeId(slug, block.id), block.type as NodeType);
      }
    }
  }
  const nodeIdOfReference = nodeIdOf(reads.issue);
  const titles = new Map<string, string>([
    [buildDispatchReference({ key, kind: "issue" }), reads.issue.title],
    ...(reads.issue.children ?? []).map((child): [string, string] => [
      buildDispatchReference({ key: child.key, kind: "issue" }),
      child.title,
    ]),
  ]);
  const questions = new Map([
    ...(reads.decisions?.entries ?? []).flatMap(({ question, ref }): [string, string][] =>
      question === null ? [] : [[ref, question]]
    ),
    ...[...(reads.issue.open_asks ?? []), ...(reads.asks ?? [])].map((ask): [string, string] => [
      buildDispatchReference({ id: ask.id, key, kind: "ask" }),
      ask.question,
    ]),
  ]);
  const titledIssue = (issueKey: string): { readonly title: string } | undefined => {
    const reference = buildDispatchReference({ key: issueKey, kind: "issue" });
    const whole = titles.get(reference);
    if (whole !== undefined) return { title: whole };
    const answered = names.get(reference);
    return answered?.kind === "issue" && !answered.gone ? { title: answered.name } : undefined;
  };
  const readingOf = (
    reference: string,
    target: ReferenceTarget | undefined,
    deleted: PostDeletion | null
  ): ReferenceNameReading | undefined => {
    const route = parseNodeReference(reference);
    const block = route !== undefined && "block" in route ? route.block : undefined;
    if (deleted !== null && (target?.kind === "artifact" || target?.kind === "block")) {
      return { words: deletedLineText(deleted, ACTOR) };
    }
    if (block !== undefined || target?.kind === "block") {
      if (target === undefined) return undefined;
      const kind = kinds.get(nodeIdOfReference(reference) ?? "");
      const word = kind === undefined ? undefined : NODE_TYPE_NAMES[kind];
      const whole = target.text_tree;
      if (whole === undefined || firstWordedBlock(whole) === undefined) {
        return word === undefined ? undefined : { words: word };
      }
      return {
        ...(word === undefined ? {} : { fallback: word }),
        taskComments: WHOLE_TEXT,
        tree: whole,
      };
    }
    if (route?.kind === "spec" || route?.kind === "artifact") {
      const own =
        route.key !== key
          ? undefined
          : route.kind === "spec"
            ? spec
            : artifactAtAddress(artifacts, route.slug);
      return documentReading(
        reads.issue,
        own,
        issueOrDocumentTitle(route, titledIssue(route.key), own ?? target)
      );
    }
    if (target === undefined) return undefined;
    if (target.kind === "ask" || target.kind === "comment" || target.kind === "message") {
      if (deleted !== null) return { words: deletedLineText(deleted, ACTOR) };
      if (target.kind !== "ask" && citesPost(route)) return { words: "" };
      const question = questions.get(reference);
      const text =
        question === undefined ? target.name : headRefs(question, QUESTION_NAME_CHARACTERS, "");
      return { taskComments: EMPTY_CUT, tree: storedReading(text, target) };
    }
    if (target.kind === "issue") {
      return { taskComments: WHOLE_TEXT, tree: titleReading(titles.get(reference) ?? target.name) };
    }
    return target.name === "" ? undefined : { words: target.name };
  };
  const chips = new Map<string, NodeChip>();
  return {
    chipOf: (reference: string): NodeChip => {
      const held = chips.get(reference);
      if (held !== undefined) return held;
      const target = names.get(reference);
      const gone = target?.gone ?? false;
      const deleted = postDeletion(target);
      const edited = deleted === null ? target?.edited_at : undefined;
      const reading = gone
        ? undefined
        : citing(reference, target, readingOf(reference, target, deleted));
      const chip: NodeChip = {
        ...(target?.ambiguous === true ? { ambiguous: true } : {}),
        answered: target !== undefined,
        ...(deleted === null ? {} : { deletedAt: deleted.at }),
        ...(deleted === null || deleted.by === null ? {} : { deletedBy: deleted.by }),
        ...(edited === undefined ? {} : { editedAt: edited }),
        gone,
        ...(reading === undefined ? {} : { reading }),
        ref: reference,
        ...(target?.status === undefined ? {} : { status: target.status }),
      };
      chips.set(reference, chip);
      return chip;
    },
    excerptOf: (reference: string): string => {
      const target = names.get(reference);
      if (target === undefined || target.gone) return "";
      return target.kind === "block"
        ? blockStatement({ text: blockHead(target.name) }).text
        : target.name;
    },
    key,
    nodeIdOf: nodeIdOfReference,
    specSlug,
    slugOf: (artifactId: string) => slugs.get(artifactId),
    treeOf: (reference: string) => names.get(reference)?.text_tree,
    viewer: reads.viewer,
  };
}

function citing(
  reference: string,
  target: ReferenceTarget | undefined,
  reading: ReferenceNameReading | undefined
): ReferenceNameReading | undefined {
  if (target === undefined || !citesPost(parseNodeReference(reference))) return reading;
  const cited: CitedPost = {
    ...(target.author === undefined ? {} : { author: target.author }),
    ...(target.ask_part === undefined ? {} : { askPart: target.ask_part }),
    ...(target.document_name === undefined ? {} : { documentName: target.document_name }),
  };
  return { ...(reading ?? { words: "" }), cited };
}

export function targetNaming(reads: IssueTreeReads): Omit<PublishedReferences, "asked"> {
  const context = treeContext(reads);
  return chipNaming((reads.targets ?? []).map((target) => context.chipOf(target.ref)));
}

export const NO_TARGET_NAMING: Omit<PublishedReferences, "asked"> = {
  ambiguous: new Set(),
  deleted: new Map(),
  edited: new Set(),
  gone: new Set(),
  readings: new Map(),
  statuses: new Map(),
  unnamed: new Set(),
};

export function chipNaming(chips: Iterable<NodeChip>): Omit<PublishedReferences, "asked"> {
  const ambiguous = new Set<string>();
  const deleted = new Map<string, PostDeletion>();
  const edited = new Set<string>();
  const gone = new Set<string>();
  const unnamed = new Set<string>();
  const readings = new Map<string, ReferenceNameReading>();
  const statuses = new Map<string, string>();
  for (const chip of chips) {
    if (chip.ambiguous === true) ambiguous.add(chip.ref);
    else if (chip.gone) gone.add(chip.ref);
    else if (chip.reading === undefined) unnamed.add(chip.ref);
    else {
      readings.set(chip.ref, chip.reading);
      if (chip.editedAt !== undefined) edited.add(chip.ref);
      const deletion = postDeletion({ deleted_at: chip.deletedAt, deleted_by: chip.deletedBy });
      if (deletion !== null) deleted.set(chip.ref, deletion);
      if (chip.status !== undefined) statuses.set(chip.ref, chip.status);
    }
  }
  return { ambiguous, deleted, edited, gone, readings, statuses, unnamed };
}

export function documentReading(
  issue: IssueDetails,
  own: Pick<Artifact, "id"> | undefined,
  title: string | undefined
): ReferenceNameReading {
  const chipWord = documentWord(issue, own);
  return title === undefined
    ? { chipWord, words: chipWord }
    : { chipWord, taskComments: WHOLE_TEXT, tree: titleReading(title) };
}

function documentWord(issue: IssueDetails, document: Pick<Artifact, "id"> | undefined): string {
  if (document === undefined) return NODE_TYPE_NAMES.document;
  if (document.id === primarySpec(issue)?.id) return PRESET_NAMES.spec;
  for (const role of ["plan", "verification"] as const) {
    if (document.id === roleDocument(issue, role)?.id) return PRESET_NAMES[role];
  }
  return NODE_TYPE_NAMES.document;
}

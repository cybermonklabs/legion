import type { Artifact, IssueDetails, ReferenceTarget } from "@legion/contracts";
import { artifactAtAddress, primarySpec, roleDocument } from "../../api/issue-cache";
import { blockWords } from "../decision-card/block-words";
import { storedReading } from "../decision-card/stored-reading";
import { type AgentText, actorLabelText } from "../refs/AgentName";
import { type CitedPost, citesPost } from "../refs/post-citation";
import { deletedLineText, type PostDeletion, postDeletion } from "../refs/post-marks";
import type { PublishedReferences, ReferenceNameReading } from "../refs/reference-names";
import { buildDispatchReference, issueOrDocumentTitle, parseNodeReference } from "../refs/routes";
import { EMPTY_CUT, WHOLE_TEXT } from "../refs/task-comments";
import { firstWordedBlock } from "../refs/tree-fragment";
import { NODE_TYPE_NAMES, PRESET_NAMES } from "./page-words";
import { titleReading } from "./statement-rules";

const ACTOR: Pick<AgentText, "label"> = { label: actorLabelText };

interface TargetReads {
  readonly issue: IssueDetails;
  readonly targets: readonly ReferenceTarget[];
}

export function targetNaming({ issue, targets }: TargetReads): Omit<PublishedReferences, "asked"> {
  const key = issue.key;
  const artifacts = issue.artifacts ?? [];
  const names = new Map(targets.map((target) => [target.ref, target]));
  const titles = new Map<string, string>([
    [buildDispatchReference({ key, kind: "issue" }), issue.title],
    ...(issue.children ?? []).map((child): [string, string] => [
      buildDispatchReference({ key: child.key, kind: "issue" }),
      child.title,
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
    target: ReferenceTarget,
    deleted: PostDeletion | null
  ): ReferenceNameReading | undefined => {
    const reference = target.ref;
    const route = parseNodeReference(reference);
    const block = route !== undefined && "block" in route ? route.block : undefined;
    if (deleted !== null && (target.kind === "artifact" || target.kind === "block")) {
      return { words: deletedLineText(deleted, ACTOR) };
    }
    if (block !== undefined || target.kind === "block") {
      const whole = target.text_tree;
      return whole === undefined || firstWordedBlock(whole) === undefined
        ? undefined
        : { taskComments: WHOLE_TEXT, tree: whole };
    }
    if (route?.kind === "spec" || route?.kind === "artifact") {
      const own =
        route.key !== key
          ? undefined
          : route.kind === "spec"
            ? primarySpec(issue)
            : artifactAtAddress(artifacts, route.slug);
      const answered = target.kind === "artifact" ? target : undefined;
      return documentReading(
        issue,
        own,
        issueOrDocumentTitle(route, titledIssue(route.key), own ?? answered)
      );
    }
    if (target.kind === "ask" || target.kind === "comment" || target.kind === "message") {
      if (deleted !== null) return { words: deletedLineText(deleted, ACTOR) };
      return target.kind === "ask" || !citesPost(route)
        ? { taskComments: EMPTY_CUT, tree: storedReading(target.name, target) }
        : { words: "" };
    }
    if (target.kind === "issue") {
      return { taskComments: WHOLE_TEXT, tree: titleReading(titles.get(reference) ?? target.name) };
    }
    const words = blockWords(target.name);
    return words === "" ? undefined : { words };
  };
  const ambiguous = new Set<string>();
  const deletions = new Map<string, PostDeletion>();
  const edited = new Set<string>();
  const gone = new Set<string>();
  const unnamed = new Set<string>();
  const readings = new Map<string, ReferenceNameReading>();
  const statuses = new Map<string, string>();
  for (const target of targets) {
    const { ref } = target;
    if (target.ambiguous === true) {
      ambiguous.add(ref);
      continue;
    }
    if (target.gone) {
      gone.add(ref);
      continue;
    }
    const deleted = postDeletion(target);
    const reading = citing(target, readingOf(target, deleted));
    if (reading === undefined) {
      unnamed.add(ref);
      continue;
    }
    readings.set(ref, reading);
    if (deleted !== null) deletions.set(ref, deleted);
    else if (target.edited_at !== undefined) edited.add(ref);
    if (target.status !== undefined) statuses.set(ref, target.status);
  }
  return { ambiguous, deleted: deletions, edited, gone, readings, statuses, unnamed };
}

function citing(
  target: ReferenceTarget,
  reading: ReferenceNameReading | undefined
): ReferenceNameReading | undefined {
  if (!citesPost(parseNodeReference(target.ref))) return reading;
  const cited: CitedPost = {
    ...(target.author === undefined ? {} : { author: target.author }),
    ...(target.ask_part === undefined ? {} : { askPart: target.ask_part }),
    ...(target.document_name === undefined ? {} : { documentName: target.document_name }),
  };
  return { ...(reading ?? { words: "" }), cited };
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

function documentReading(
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

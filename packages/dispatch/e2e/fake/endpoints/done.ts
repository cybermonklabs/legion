import { ISSUE_LABEL_MAX, MAX_ISSUE_LABELS } from "@legion/contracts/dispatch-api-constants";

import type { Result } from "../../../web/src/api/paths";
import { carriesEveryLabel, labelKey } from "../../../web/src/components/list/label-match";
import { compareTimestamps } from "../../../web/src/lib/timestamps";
import {
  type Answer,
  type Ask,
  answers,
  type Endpoint,
  getEndpoint,
  refusal,
  singleQuery,
  UnmodelledQuery,
} from "../endpoint";
import { type AskThread, canonicalLogin, type World } from "../world";
import { tree } from "./threads";

type AnswerItem = NonNullable<Result<"/api/v2/me/answers", "get">["items"]>[number];

const REPO_LABEL = "repo:";
const REPO_LABEL_MAX = REPO_LABEL.length + 39 + 1 + 100;
const THREAD_KINDS: Readonly<Record<string, true>> = { agent: true, reply: true };

function pickedLabels(ask: Ask): { readonly refused: Answer } | { readonly picked: string[] } {
  const values = ask.query.getAll("label");
  if (values.length > MAX_ISSUE_LABELS) {
    return {
      refused: refusal(
        "LABELS_INPUT",
        `at most ${MAX_ISSUE_LABELS} labels, and ${values.length} were sent`,
        400
      ),
    };
  }
  const picked: string[] = [];
  for (const value of values) {
    const label = value.trim();
    const most = label.toLowerCase().startsWith(REPO_LABEL) ? REPO_LABEL_MAX : ISSUE_LABEL_MAX;
    if (label.length === 0 || label.length > most) {
      return {
        refused: refusal("LABELS_INPUT", `each label must be 1 to ${most} characters`, 400),
      };
    }
    if (!picked.some((held) => labelKey(held) === labelKey(label))) picked.push(label);
  }
  return { picked };
}

function countOf(ask: Ask, name: string, least: number, most: number, fallback: number): number {
  const raw = singleQuery(ask, name);
  if (raw === undefined) return fallback;
  const value = Number(raw);
  if (!/^\d+$/u.test(raw) || value < least || value > most) {
    throw new UnmodelledQuery(`${name}=${raw} is a refusal the fake does not model`);
  }
  return value;
}

function issueLabels(thread: AskThread): readonly string[] {
  return thread.issue.labels ?? [];
}

function answerItem(thread: AskThread, index: number, at: string): AnswerItem {
  return {
    agreement: null,
    answer: {
      at,
      selected: [...(thread.answer?.selected ?? [])],
      selected_trees: (thread.answer?.selected ?? []).map(tree),
      text: null,
      user: thread.answer?.by ?? "",
    },
    ask_id: thread.id,
    ask_kind: "question",
    ask_state: "answered",
    at,
    current: true,
    edited_at: null,
    event_id: index + 1,
    kind: "answer",
    labels: [...issueLabels(thread)],
    owner: { issue: { key: thread.issue.key, title: thread.issue.title } },
    project: thread.issue.project,
    question: thread.question,
    question_tree: tree(thread.question),
    ref: `/issues/${thread.issue.key}/asks/${thread.id}`,
    root: thread.issue.key,
    through_token: null,
    waiting_on_person: null,
  };
}

function answeredAt(thread: AskThread): string {
  return new Date(Date.parse(thread.at) + 500).toISOString();
}

export const myAnswersV2: Endpoint = {
  answer: (world: World, ask: Ask) => {
    const labels = pickedLabels(ask);
    if ("refused" in labels) return labels.refused;
    const limit = countOf(ask, "limit", 1, 200, 50);
    const offset = countOf(ask, "offset", 0, Number.MAX_SAFE_INTEGER, 0);
    const login = canonicalLogin(world.signedInAs.login);
    const items = world.threads
      .flatMap((thread, index) =>
        thread.answer !== null && canonicalLogin(thread.answer.by) === login
          ? [answerItem(thread, index, answeredAt(thread))]
          : []
      )
      .filter((item) => carriesEveryLabel(item.labels, labels.picked))
      .sort((left, right) => compareTimestamps(right.at, left.at));
    return answers({
      items: items.slice(offset, offset + limit),
      limit,
      offset,
      total: items.length,
    } satisfies Result<"/api/v2/me/answers", "get">);
  },
  method: "GET",
  path: "/api/v2/me/answers",
  queries: ["label", "limit", "offset"],
};

export const myDismissedThreadsV2: Endpoint = {
  answer: (world: World, ask: Ask) => {
    const state = singleQuery(ask, "state");
    if (state !== "dismissed") {
      throw new UnmodelledQuery(`expected state=dismissed, got ${state ?? "none"}`);
    }
    const kinds = ask.query.getAll("kind").flatMap((kind) => kind.split(","));
    if (kinds.some((kind) => THREAD_KINDS[kind] !== true)) {
      throw new UnmodelledQuery(`unknown thread kind: ${kinds.join(",")}`);
    }
    const labels = pickedLabels(ask);
    if ("refused" in labels) return labels.refused;
    const limit = countOf(ask, "limit", 1, 200, 50);
    return answers({
      as_of: world.at,
      items: [],
      limit,
      offset: 0,
      total: null,
    } satisfies Result<"/api/v2/me/threads", "get">);
  },
  method: "GET",
  path: "/api/v2/me/threads",
  queries: ["before", "kind", "label", "limit", "state"],
};

const noAgreeMarks = getEndpoint(
  "/api/v1/me/agreements",
  (_world, ask) => ({
    limit: countOf(ask, "limit", 1, 200, 50),
    offset: countOf(ask, "offset", 0, Number.MAX_SAFE_INTEGER, 0),
    rows: [],
    total: 0,
  }),
  ["ask", "limit", "offset"]
);

export const doneEndpoints: readonly Endpoint[] = [myAnswersV2, myDismissedThreadsV2, noAgreeMarks];

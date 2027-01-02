import { randomUUID } from "node:crypto";
import { STATUS_CODES } from "node:http";
import type { IssueTreeNode, NodeOperation } from "@legion/contracts/dispatch-api-v2";

import type { Result } from "../../../web/src/api/paths";
import type { Actor, CommentWithTrees, IssueAskRow } from "../../../web/src/api/types";
import { compareTimestamps } from "../../../web/src/lib/timestamps";
import { markdownTree } from "../documents";
import {
  type Answer,
  type Ask,
  answers,
  type Endpoint,
  named,
  refusal,
  respond,
  singleQuery,
  UnmodelledQuery,
  UnmodelledRequest,
} from "../endpoint";
import { changeIssueState, isIssueClosed, issueState, scenarioIssue } from "../issue-state";
import { replyStore, type World } from "../world";
import { issueAsksRead } from "./issues";
import { repliesOf } from "./threads";

export type RowKind = "comment" | "ask" | "requirement" | "check";
type Proposal = "proposed" | "settled";

export interface ConversationRow {
  readonly kind: RowKind;
  readonly id: string;
  readonly author: Actor;
  readonly text: string;
  readonly at: string;
  readonly under: string;
  readonly state?: Proposal;
  readonly options?: readonly string[];
  readonly answer?: {
    readonly by: string;
    readonly selected: readonly string[];
    readonly text: string | null;
    readonly at: string;
  };
  readonly serves?: readonly string[];
  readonly fields?: Readonly<Record<string, string>>;
}

export interface ConversationSeed {
  readonly issue: { readonly key: string; readonly title: string };
  readonly rows: readonly ConversationRow[];
}

interface Held {
  kind: RowKind;
  id: string;
  author: Actor;
  text: string;
  madeAt: string;
  editedAt: string | null;
  under: string;
  reply: boolean;
  state: "live" | "deleted" | "withdrawn" | Proposal | "gone";
  before: Proposal | null;
  removed: { by: Actor; at: string } | null;
  revision: number;
  options: readonly string[];
  answer: {
    by: string;
    selected: string[];
    text: string | null;
    at: string;
    firstAt: string;
  } | null;
  resolution: { kind: string; reason: string; by: Actor; at: string } | null;
  closeWithdrew: boolean;
  serves: string[];
  fields: Record<string, string>;
}

interface Conversation {
  rows: Held[];
  revision: number;
  closedAt: string | null;
}

type Refusal = (code: string, detail: string, status: number, extra?: object) => never;

class Refused extends Error {
  constructor(readonly answer: Answer) {
    super("refused");
  }
}

const PROBLEM_TYPE_BASE = "https://cybermonklabs.github.io/legion/dispatch/reference/problems/";

const problem: Refusal = (code, detail, status, extra = {}) => {
  throw new Refused({
    body: {
      type: `${PROBLEM_TYPE_BASE}#${code.toLowerCase()}`,
      title: STATUS_CODES[status] ?? "",
      status,
      detail,
      code,
      error: detail,
      ...extra,
    },
    headers: { "content-type": "application/problem+json" },
    status,
  });
};

const plain: Refusal = (code, detail, status, extra = {}) => {
  const refused = refusal(code, detail, status);
  throw new Refused({ ...refused, body: { ...(refused.body as object), ...extra } });
};

function tree(text: string) {
  return text === "" ? { content: [], type: "doc" } : markdownTree(text);
}

function actorOut(who: Actor): Actor {
  return who.kind === "user" ? { ...who, proven: true } : who;
}

function isProposal(row: Pick<Held, "kind">): boolean {
  return row.kind === "requirement" || row.kind === "check";
}

function now(): string {
  return new Date().toISOString();
}

function bodyOf(ask: Ask, allowed: readonly string[]): Record<string, unknown> {
  let read: unknown;
  try {
    read = JSON.parse(ask.body?.toString("utf8") ?? "");
  } catch {
    throw new UnmodelledRequest("expected a JSON object body");
  }
  if (typeof read !== "object" || read === null || Array.isArray(read)) {
    throw new UnmodelledRequest("expected a JSON object body");
  }
  const extra = Object.keys(read).filter((name) => !allowed.includes(name));
  if (extra.length > 0) throw new UnmodelledRequest(`unmodelled field: ${extra.sort().join(", ")}`);
  return Object.fromEntries(Object.entries(read));
}

function words(value: unknown): string {
  const text = typeof value === "string" ? value.trim() : "";
  tree(text);
  return text;
}

function heldOf(
  given: Pick<Held, "kind" | "id" | "author" | "text" | "madeAt" | "under" | "revision"> &
    Partial<Held>
): Held {
  return {
    answer: null,
    before: null,
    editedAt: null,
    fields: {},
    options: [],
    removed: null,
    reply: false,
    closeWithdrew: false,
    resolution: null,
    serves: [],
    state: "live",
    ...given,
  };
}

export function conversationEndpoints(
  seed: ConversationSeed,
  rest: readonly Endpoint[] = []
): readonly Endpoint[] {
  const { key } = seed.issue;
  const root = `dispatch://${key}`;
  const held = new WeakMap<ReturnType<typeof replyStore>, Conversation>();

  function addressOf(row: Pick<Held, "id" | "kind">): string {
    return row.kind === "comment" || row.kind === "ask"
      ? `dispatch://${key}/${row.kind}/${row.id}`
      : `dispatch://${row.kind}/${row.id}`;
  }

  function byAddress(rows: readonly Held[], address: string): Held | undefined {
    return rows.find((row) => addressOf(row) === address);
  }

  function childrenOf(rows: readonly Held[], address: string): Held[] {
    return rows.filter((row) => row.under === address);
  }

  function followClose(world: World, given: Conversation): void {
    const closedAt = issueState(world, key)?.closedAt ?? null;
    if (closedAt === given.closedAt) return;
    given.closedAt = closedAt;
    for (const row of given.rows) {
      if (
        closedAt !== null &&
        row.kind === "ask" &&
        row.state === "live" &&
        askState(row) === "open"
      ) {
        row.resolution = {
          at: closedAt,
          by: person(world),
          kind: "withdrawn",
          reason: `Withdrawn by the close of ${key}.`,
        };
        row.closeWithdrew = true;
        bump(given, row);
      } else if (closedAt === null && row.closeWithdrew) {
        row.resolution = null;
        row.closeWithdrew = false;
        bump(given, row);
      }
    }
  }

  function adopt(world: World, given: Conversation): void {
    for (const thread of world.threads) {
      const ask = given.rows.find((row) => row.kind === "ask" && row.id === thread.id);
      if (ask === undefined) continue;
      for (const written of repliesOf(world, thread)) {
        if (given.rows.some((row) => row.id === written.id)) continue;
        const row = heldOf({
          author: written.author,
          id: written.id,
          kind: "comment",
          madeAt: written.at,
          reply: true,
          revision: 0,
          text: written.body,
          under: addressOf(ask),
        });
        bump(given, row);
        placeAfter(given.rows, row, row.under, undefined);
      }
    }
  }

  function conversation(world: World): Conversation {
    const shared = replyStore(world);
    let found = held.get(shared);
    if (found === undefined) {
      const rows = seed.rows.map((row, index) =>
        heldOf({
          answer:
            row.answer === undefined
              ? null
              : { ...row.answer, firstAt: row.answer.at, selected: [...row.answer.selected] },
          author: row.author,
          fields: { ...row.fields },
          id: row.id,
          kind: row.kind,
          madeAt: row.at,
          options: row.options ?? [],
          revision: index + 1,
          serves: [...(row.serves ?? [])],
          state: row.state ?? "live",
          text: row.text,
          under: row.under,
        })
      );
      for (const row of rows) {
        const above = byAddress(rows, row.under);
        row.reply = row.kind === "comment" && (above?.kind === "ask" || above?.kind === "comment");
      }
      found = { closedAt: null, revision: rows.length, rows };
      held.set(shared, found);
    }
    followClose(world, found);
    adopt(world, found);
    return found;
  }

  function keepOnThread(world: World, rows: readonly Held[], row: Held): void {
    const above = byAddress(rows, row.under);
    if (!row.reply || above?.kind !== "ask") return;
    if (!world.threads.some((thread) => thread.id === above.id)) return;
    const written = replyStore(world);
    const reply = { at: row.madeAt, author: row.author, body: row.text, id: row.id };
    written.set(above.id, [...(written.get(above.id) ?? []), reply]);
  }

  function listed(rows: readonly Held[], row: Held): boolean {
    if (row.state !== "deleted" && row.state !== "withdrawn") return true;
    return childrenOf(rows, addressOf(row)).some((child) => listed(rows, child));
  }

  function nodeOut(rows: readonly Held[], row: Held, parent: Held | undefined): IssueTreeNode {
    const children = childrenOf(rows, addressOf(row)).filter((child) => listed(rows, child));
    const text = row.state === "deleted" ? "" : row.text;
    const removed =
      row.removed === null ? undefined : { at: row.removed.at, by: actorOut(row.removed.by) };
    const openWords =
      row.state === "live" &&
      (row.kind === "comment" || (row.kind === "ask" && askState(row) === "open"));
    return {
      attributes: row.kind === "check" ? { ...row.fields } : {},
      author: [actorOut(row.author)],
      child_count: children.length,
      id: row.id,
      kind: row.kind,
      made_at: row.madeAt,
      parent:
        parent === undefined
          ? { first_line: seed.issue.title, id: key, kind: "issue", supertag: "issue" }
          : {
              first_line: (parent.state === "deleted" ? "" : parent.text).split("\n")[0] ?? "",
              id: parent.id,
              kind: parent.kind,
              supertag: parent.kind,
            },
      rank: null,
      role: "tree",
      state: row.state === "gone" ? "rejected" : row.state,
      supertag: row.kind,
      text,
      text_tree: tree(text),
      visibility: "project",
      ...(isProposal(row) ? { revision: String(row.revision) } : { under: row.under }),
      ...(row.kind === "check" ? { serves: [...row.serves] } : {}),
      ...(row.editedAt === null ? {} : { edited_at: row.editedAt }),
      ...(openWords ? { words_revision: String(row.revision) } : {}),
      ...(removed !== undefined && row.state === "gone"
        ? { rejected_at: removed.at, rejected_by: removed.by }
        : {}),
      ...(removed !== undefined && row.state === "deleted"
        ? { deleted_at: removed.at, deleted_by: removed.by }
        : {}),
      ...(removed !== undefined && row.state === "withdrawn"
        ? { withdrawn_at: removed.at, withdrawn_by: removed.by }
        : {}),
      ...(row.resolution === null
        ? {}
        : {
            resolution: {
              at: row.resolution.at,
              by: actorOut(row.resolution.by),
              kind: row.resolution.kind,
              reason: row.resolution.reason,
              reason_tree: tree(row.resolution.reason),
            },
          }),
      ...(row.answer === null
        ? {}
        : {
            answer: {
              at: row.answer.at,
              by: { id: row.answer.by, kind: "user" },
              first_at: row.answer.firstAt,
              selected: [...row.answer.selected],
              selected_trees: row.answer.selected.map(tree),
              text: row.answer.text,
              ...(row.answer.text === null ? {} : { text_tree: tree(row.answer.text) }),
            },
          }),
    };
  }

  function walk(rows: readonly Held[]): IssueTreeNode[] {
    const out: IssueTreeNode[] = [];
    const visit = (address: string, parent: Held | undefined) => {
      for (const row of childrenOf(rows, address)) {
        if (!listed(rows, row)) continue;
        out.push(nodeOut(rows, row, parent));
        visit(addressOf(row), row);
      }
    };
    visit(root, undefined);
    return out;
  }

  function askState(row: Held): "open" | "answered" | "resolved" {
    if (row.resolution !== null) return "resolved";
    return row.answer === null ? "open" : "answered";
  }

  function repliesUnder(rows: readonly Held[], row: Held): Held[] {
    return childrenOf(rows, addressOf(row)).filter((child) => child.reply);
  }

  function lastReply(rows: readonly Held[], ask: Held): IssueAskRow["last_reply"] {
    let newest: Held | undefined;
    for (const row of repliesUnder(rows, ask)) {
      const order = newest === undefined ? 1 : compareTimestamps(row.madeAt, newest.madeAt);
      if (order > 0 || (order === 0 && newest !== undefined && row.id > newest.id)) newest = row;
    }
    return newest === undefined
      ? null
      : { author: actorOut(newest.author), created_at: newest.madeAt };
  }

  function askRow(world: World, row: Held): IssueAskRow {
    return {
      anchor: null,
      answer:
        row.answer === null
          ? null
          : {
              at: row.answer.at,
              selected: [...row.answer.selected],
              selected_trees: row.answer.selected.map(tree),
              text: row.answer.text,
              user: row.answer.by,
            },
      artifact_id: null,
      asked_of: null,
      asked_of_at: null,
      asked_of_by: null,
      author: actorOut(row.author),
      block_id: null,
      created_at: row.madeAt,
      edited_at: row.editedAt,
      id: row.id,
      issue_key: key,
      kind: "question",
      last_reply: lastReply(conversation(world).rows, row),
      multiple: false,
      options: row.options.map((label, index) => ({
        id: `b${index + 2}`,
        label,
        label_tree: tree(label),
      })),
      question: row.text,
      question_tree: tree(row.text),
      revision: row.revision,
      state: askState(row),
      urgency: "med",
      waiting_on_person: world.signedInAs.login,
      ...(row.resolution === null
        ? {}
        : {
            resolution: {
              actor: actorOut(row.resolution.by),
              at: row.resolution.at,
              kind: row.resolution.kind,
              reason: row.resolution.reason,
            },
          }),
    };
  }

  function askWritten(world: World, row: Held) {
    return {
      ...askRow(world, row),
      document: null,
      issue: { assignee: world.signedInAs.login, key, title: seed.issue.title },
      opened_event_id: 1,
      priority: null,
      ref: `/issues/${key}/asks/${row.id}`,
      state: askState(row),
      urgency: "med" as const,
    };
  }

  function commentOut(rows: readonly Held[], row: Held) {
    const above = byAddress(rows, row.under);
    const body = row.state === "deleted" ? "" : row.text;
    return {
      anchor: null,
      answers: null,
      artifact_id: null,
      ask_id: row.reply && above?.kind === "ask" ? above.id : null,
      author: actorOut(row.author),
      body,
      body_tree: tree(body),
      broadcast_id: null,
      created_at: row.madeAt,
      deleted_at: row.state === "deleted" ? (row.removed?.at ?? null) : null,
      deleted_by: row.state === "deleted" && row.removed !== null ? actorOut(row.removed.by) : null,
      deliveries: [],
      direct_session_id: null,
      edited_at: row.editedAt,
      id: row.id,
      issue_key: key,
      mentions: [],
      reply_block: null,
      reply_to: row.reply && above?.kind === "comment" ? above.id : null,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      suggestion: null,
      turn: null,
    } satisfies CommentWithTrees;
  }

  function person(world: World): Actor {
    return { id: world.signedInAs.login, kind: "user" };
  }

  function bump(given: Conversation, row: Held): void {
    given.revision += 1;
    row.revision = given.revision;
  }

  function placeAfter(rows: Held[], row: Held, under: string, after: string | undefined): void {
    const at = rows.indexOf(row);
    if (at !== -1) rows.splice(at, 1);
    const siblings = childrenOf(rows, under);
    const first = siblings[0];
    const above = siblings.find((each) => addressOf(each) === after);
    const index =
      after === under && first !== undefined
        ? rows.indexOf(first)
        : above === undefined
          ? rows.length
          : rows.indexOf(above) + 1;
    rows.splice(index, 0, row);
  }

  function readableUnder(rows: readonly Held[], under: unknown, refuse: Refusal): string {
    if (under === root) return root;
    const above = typeof under === "string" ? byAddress(rows, under) : undefined;
    if (above === undefined || above.state === "deleted") {
      return refuse("UNDER_INPUT", `under names no node of ${key} the caller can read`, 400);
    }
    return addressOf(above);
  }

  function readableAfter(rows: readonly Held[], under: string, after: unknown, refuse: Refusal) {
    if (after === undefined) return undefined;
    if (after === under) return under;
    const sibling = childrenOf(rows, under).find((row) => addressOf(row) === after);
    if (sibling === undefined) {
      return refuse("UNDER_INPUT", `after names no node that stands right under ${under}`, 400);
    }
    return addressOf(sibling);
  }

  function within(rows: readonly Held[], address: string, top: Held): boolean {
    const seen = new Set<string>();
    for (let current = address; current !== root && !seen.has(current); ) {
      if (current === addressOf(top)) return true;
      seen.add(current);
      const above = byAddress(rows, current);
      if (above === undefined) return false;
      current = above.under;
    }
    return false;
  }

  function guarded(endpoint: Endpoint): Endpoint {
    return {
      ...endpoint,
      answer: (world, ask) => {
        try {
          return endpoint.answer(world, ask);
        } catch (error) {
          if (error instanceof Refused) return error.answer;
          throw error;
        }
      },
    };
  }

  function mine(endpoint: Endpoint, owns: (world: World, ask: Ask) => boolean): Endpoint {
    return {
      ...endpoint,
      answer: (world, ask) => {
        if (owns(world, ask)) {
          const answer = guarded(endpoint).answer(world, ask);
          if (ask.method !== "GET" && answer.status < 300) changeIssueState(world, key, {});
          return answer;
        }
        const other = respond(rest, world, ask);
        if ("unanswered" in other) throw new UnmodelledRequest(other.unanswered);
        return other;
      },
    };
  }

  const onIssue = (endpoint: Endpoint) =>
    mine(endpoint, (_world, ask) => named(endpoint, ask).key === key);

  const onRow = (endpoint: Endpoint, kind: RowKind) =>
    mine(endpoint, (world, ask) => rowOf(world, kind, named(endpoint, ask).id) !== undefined);

  function rowOf(world: World, kind: RowKind, id: string | undefined): Held | undefined {
    return conversation(world).rows.find((row) => row.kind === kind && row.id === id);
  }

  function heldRow(world: World, endpoint: Endpoint, ask: Ask, kind: RowKind): Held {
    const row = rowOf(world, kind, named(endpoint, ask).id);
    if (row === undefined) throw new UnmodelledRequest(`${kind} absent from the fixture`);
    return row;
  }

  const treeRead: Endpoint = {
    answer: (world, ask) => {
      if (singleQuery(ask, "view") !== "conversation") {
        throw new UnmodelledQuery("expected view=conversation");
      }
      if (singleQuery(ask, "cursor") !== undefined) {
        throw new UnmodelledQuery("the fake answers the whole tree on its first page");
      }
      const open = !isIssueClosed(world, key);
      const body: Result<"/api/v2/issues/{key}/tree", "get"> = {
        comments_before: null,
        converted: false,
        cursor: null,
        document_nodes: [],
        documents: null,
        issue: key,
        may_settle: open,
        may_write: open,
        nodes: walk(conversation(world).rows),
        remaining: null,
        tuples: [],
        view: "conversation",
      };
      return answers(body);
    },
    method: "GET",
    path: "/api/v2/issues/{key}/tree",
    queries: ["cursor", "view"],
  };

  function askHistory(
    rows: readonly Held[],
    row: Held,
    answer: IssueAskRow["answer"]
  ): NonNullable<IssueAskRow["thread"]> {
    return {
      answers: answer === null ? [] : [answer],
      claimant: null,
      edits: [],
      followers: [],
      replies: repliesUnder(rows, row).map((child) => commentOut(rows, child)),
      route: null,
      route_holder: null,
      route_status: null,
      route_status_reason: null,
    };
  }

  const asksRead = issueAsksRead((world, _key, includeThread = false) => {
    const { rows } = conversation(world);
    return rows
      .filter((row) => row.kind === "ask")
      .map((row) => {
        const ask = askRow(world, row);
        return includeThread ? { ...ask, thread: askHistory(rows, row, ask.answer) } : ask;
      });
  });

  const askRead: Endpoint = {
    answer: (world, ask) => {
      const row = heldRow(world, askRead, ask, "ask");
      const rows = conversation(world).rows;
      const { last_reply: _, ...asked } = askRow(world, row);
      const body: Result<"/api/v1/asks/{id}", "get"> = {
        ...askHistory(rows, row, asked.answer),
        ask: { ...asked, opened_event_id: 1, referenced_by_count: 0 },
      };
      return answers(body);
    },
    method: "GET",
    path: "/api/v1/asks/{id}",
  };

  const commentRead: Endpoint = {
    answer: (world, ask) => {
      const row = heldRow(world, commentRead, ask, "comment");
      const rows = conversation(world).rows;
      const body: Result<"/api/v1/comments/{id}", "get"> = {
        comment: commentOut(rows, row),
        replies: repliesUnder(rows, row).map((child) => commentOut(rows, child)),
      };
      return answers(body);
    },
    method: "GET",
    path: "/api/v1/comments/{id}",
  };

  function referenceTarget(world: World, ref: string) {
    if (ref === root) {
      const status = issueState(world, key)?.status ?? "triage";
      return {
        gone: false,
        kind: "issue",
        name: seed.issue.title,
        name_tree: tree(seed.issue.title),
        ref,
        status,
      };
    }
    const row = byAddress(conversation(world).rows, ref);
    if (row === undefined) throw new UnmodelledRequest(`${ref} names no row of the fixture`);
    if (row.state === "gone") return { gone: true, kind: row.kind, name: "", ref };
    const name = row.state === "deleted" ? "" : row.text;
    return {
      author: actorOut(row.author),
      gone: false,
      kind: row.kind,
      name,
      name_tree: tree(name),
      ref,
      ...(row.editedAt === null ? {} : { edited_at: row.editedAt }),
      ...(row.state === "deleted" && row.removed !== null
        ? { deleted_at: row.removed.at, deleted_by: actorOut(row.removed.by) }
        : {}),
    };
  }

  const referenceTargets: Endpoint = {
    answer: (world, ask) => {
      const body: Result<"/api/v1/reference-targets", "get"> = {
        targets: ask.query.getAll("ref").map((ref) => referenceTarget(world, ref)),
      };
      return answers(body);
    },
    method: "GET",
    path: "/api/v1/reference-targets",
    queries: ["ref"],
  };

  const ROW_REFERENCE = /^dispatch:\/\/([A-Z][A-Z0-9]*-[0-9]+)\/(comment|ask)\/([^/?#]+)$/u;
  const WHOLE_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/iu;

  function idPrefix(id: string): boolean {
    return id.length >= 8 && /^[0-9a-f][0-9a-f-]*$/iu.test(id) && !WHOLE_ID.test(id);
  }

  function nodeReference(ask: Ask): { kind: "comment" | "ask"; id: string } | undefined {
    const to = ask.query.getAll("to");
    const view = ask.query.getAll("view");
    if (to.length !== 1 || view.length !== 1 || view[0] !== "node") return undefined;
    if ([...ask.query.keys()].some((name) => name !== "to" && name !== "view")) return undefined;
    const found = ROW_REFERENCE.exec(to[0] ?? "");
    if (found?.[1] !== key) return undefined;
    const [, , kind, id] = found;
    if ((kind !== "comment" && kind !== "ask") || id === undefined) return undefined;
    return WHOLE_ID.test(id) || idPrefix(id) ? { id, kind } : undefined;
  }

  function parentOf(rows: readonly Held[], row: Held) {
    const above = row.kind === "comment" ? byAddress(rows, row.under) : undefined;
    if (above !== undefined && (above.kind === "comment" || above.kind === "ask")) {
      return { id: above.id, kind: above.kind, question_document: null, ref: addressOf(above) };
    }
    if (row.under !== root && row.kind === "comment") {
      throw new UnmodelledRequest(`${addressOf(row)} sits under ${row.under}`);
    }
    return { id: key, kind: "issue", question_document: null, ref: root };
  }

  const referenceNode: Endpoint = {
    answer: (world, ask) => {
      const named = nodeReference(ask);
      if (named === undefined) throw new UnmodelledQuery("expected to=ROW and view=node");
      const { rows } = conversation(world);
      const whole = WHOLE_ID.test(named.id);
      const matches = rows.filter(
        (row) =>
          row.kind === named.kind &&
          (whole ? row.id === named.id.toLowerCase() : row.id.startsWith(named.id.toLowerCase()))
      );
      if (matches.length > 1) throw new UnmodelledRequest(`${named.id} names more than one row`);
      const [row] = matches;
      if (row === undefined) {
        if (!whole) throw new UnmodelledRequest(`no ${named.kind} starts with ${named.id}`);
        return refusal("NOT_FOUND", `no ${named.kind} at ${named.id}`, 404);
      }
      if (row.state !== "live") throw new UnmodelledRequest(`${addressOf(row)} is ${row.state}`);
      const trees = ask.headers.get("dispatch-trees") === "1";
      const changedAt = row.editedAt ?? row.madeAt;
      return answers({
        edges: [],
        node: {
          changed_at: changedAt,
          changed_by: [actorOut(row.author)],
          ...(row.kind === "comment" && row.editedAt !== null ? { edited_at: row.editedAt } : {}),
          id: row.id,
          issue_key: key,
          kind: named.kind,
          made_at: row.madeAt,
          made_by: [actorOut(row.author)],
          parent: parentOf(rows, row),
          parent_version: null,
          project: scenarioIssue(world, key)?.project ?? "",
          question_document: null,
          ref: addressOf(row),
          state: "live",
          ...(row.text === "" ? {} : { text: row.text }),
          ...(trees ? { text_tree: tree(row.text) } : {}),
          visibility: "project",
        },
      } satisfies Result<"/api/v1/references", "get">);
    },
    method: "GET",
    path: "/api/v1/references",
    queries: ["dependency_kind", "from", "kind", "since", "to", "view"],
  };

  function applyOps(world: World, given: Conversation, ops: readonly NodeOperation[]) {
    const refuse = problem;
    const work: Conversation = { ...given, rows: given.rows.map((row) => ({ ...row })) };
    const { rows } = work;
    const acted: Held[] = [];
    const writer = person(world);
    const at = now();
    const target = (name: unknown): Held => {
      const earlier = typeof name === "string" ? /^op:(\d+)$/u.exec(name) : null;
      const found =
        earlier === null
          ? typeof name === "string"
            ? byAddress(rows, name)
            : undefined
          : acted[Number(earlier[1]) - 1];
      if (found === undefined) return refuse("NOT_FOUND", `no node ${String(name)} on ${key}`, 404);
      return found;
    };
    if (ops.length < 1 || ops.length > 100) {
      refuse("NODE_OPERATION_INPUT", "a write holds 1 to 100 ops", 400);
    }
    for (const [index, op] of ops.entries()) {
      const place = `op ${index + 1}`;
      if (op.informed_by !== undefined || op.of !== undefined || op.kind === "supersession") {
        throw new UnmodelledRequest(`${place}: the fake models no informed_by or supersession`);
      }
      const extra = (["text", "under", "after", "serves", "fields"] as const).filter(
        (name) => op[name] !== undefined
      );
      if (["settle", "unsettle", "delete", "restore"].includes(op.op) && extra.length > 0) {
        refuse("NODE_OPERATION_INPUT", `${place}: ${op.op} takes no ${extra.join(", ")}`, 400);
      }
      if (op.op === "create") {
        const kind = op.kind;
        if (kind !== "requirement" && kind !== "check") {
          return refuse(
            "NODE_OPERATION_INPUT",
            `${place}: create needs kind requirement or check`,
            400
          );
        }
        const text = words(op.text);
        if (text === "") refuse("NODE_OPERATION_INPUT", `${place}: create needs text`, 400);
        const serves = (op.serves ?? []).map((name) => addressOf(target(name)));
        const source = op.under === undefined ? undefined : target(op.under);
        const under =
          source === undefined ? (kind === "check" ? serves[0] : undefined) : addressOf(source);
        if (kind === "check") {
          if (under === undefined || !serves.includes(under)) {
            refuse(
              "NODE_NEEDS_SOURCE",
              `${place}: a check stands under a requirement it serves`,
              400
            );
          }
          const fields = op.fields ?? {};
          if (
            (fields.when ?? "before_merge") === "before_merge" &&
            words(fields.negative_control) === ""
          ) {
            refuse(
              "NEGATIVE_CONTROL_REQUIRED",
              `${place}: a before_merge check needs negative_control`,
              400
            );
          }
        } else {
          const repliedTo =
            source !== undefined &&
            childrenOf(rows, addressOf(source)).some(
              (child) => child.kind === "comment" && child.author.kind === "user"
            );
          const eligible =
            source !== undefined &&
            source.state !== "deleted" &&
            ((source.kind === "ask" && source.answer !== null) ||
              (source.kind === "comment" && (source.author.kind === "user" || repliedTo)));
          if (!eligible) {
            refuse(
              "NODE_NEEDS_SOURCE",
              `${place}: ${String(op.under)} cannot be a requirement's source`,
              400
            );
          }
        }
        const stands = under ?? root;
        const after = readableAfter(rows, stands, op.after, refuse);
        const row = heldOf({
          author: writer,
          fields: Object.fromEntries(
            Object.entries(op.fields ?? {}).filter(
              (entry): entry is [string, string] => typeof entry[1] === "string"
            )
          ),
          id: randomUUID(),
          kind,
          madeAt: at,
          revision: 0,
          serves,
          state: "settled",
          text,
          under: stands,
        });
        bump(work, row);
        placeAfter(rows, row, stands, after);
        acted.push(row);
        continue;
      }
      const row = target(op.node);
      acted.push(row);
      if (!isProposal(row) && op.op !== "move") {
        refuse("NODE_OPERATION_INPUT", `${place}: ${op.op} takes a requirement or a check`, 400);
      }
      if (op.revision !== undefined && isProposal(row) && op.revision !== String(row.revision)) {
        refuse("NODE_CHANGED", `${addressOf(row)} changed since revision ${op.revision}`, 409, {
          current_revision: String(row.revision),
          node: addressOf(row),
        });
      }
      if (row.state === "gone" && op.op !== "restore" && op.op !== "move") {
        refuse("NODE_GONE", `${addressOf(row)} is gone`, 409);
      }
      switch (op.op) {
        case "text": {
          const text = words(op.text);
          if (text === "") refuse("NODE_OPERATION_INPUT", `${place}: text needs text`, 400);
          if (text === row.text) break;
          row.text = text;
          row.editedAt = at;
          bump(work, row);
          break;
        }
        case "set":
          for (const [name, value] of Object.entries(op.fields ?? {})) {
            if (value === "") delete row.fields[name];
            else if (typeof value === "string") row.fields[name] = value;
          }
          if (op.serves !== undefined)
            row.serves = op.serves.map((name) => addressOf(target(name)));
          bump(work, row);
          break;
        case "move": {
          if (row.kind === "comment" && row.reply) {
            refuse("NODE_OPERATION_INPUT", `${place}: a reply stays with what it answers`, 400);
          }
          if (row.state === "deleted") refuse("NODE_GONE", `${addressOf(row)} is deleted`, 409);
          const under = readableUnder(rows, op.under, refuse);
          if (within(rows, under, row)) {
            refuse("NODE_UNDER_ITSELF", `${place}: ${under} stands under the node it moves`, 409);
          }
          const after = readableAfter(rows, under, op.after, refuse);
          if (after === undefined && under === row.under) break;
          row.under = under;
          placeAfter(rows, row, under, after);
          if (isProposal(row)) bump(work, row);
          break;
        }
        case "settle":
          if (row.state !== "proposed")
            refuse("NODE_NOT_PROPOSED", `${addressOf(row)} is not proposed`, 409);
          row.state = "settled";
          bump(work, row);
          break;
        case "unsettle":
          if (row.state !== "settled")
            refuse("NODE_NOT_SETTLED", `${addressOf(row)} is not settled`, 409);
          row.state = "proposed";
          bump(work, row);
          break;
        case "delete":
          row.before = row.state === "settled" ? "settled" : "proposed";
          row.state = "gone";
          row.removed = { at, by: writer };
          bump(work, row);
          break;
        case "restore":
          if (row.state !== "gone") refuse("NODE_NOT_GONE", `${addressOf(row)} is not gone`, 409);
          row.state = row.before ?? "proposed";
          row.before = null;
          row.removed = null;
          bump(work, row);
          break;
        default:
          refuse("NODE_OPERATION_INPUT", `${place}: unknown op ${String(op.op)}`, 400);
      }
    }
    const stranded = rows.filter(
      (row) =>
        row.kind === "check" &&
        row.state !== "gone" &&
        !row.serves.some((name) => {
          const served = byAddress(rows, name);
          return served !== undefined && served.state !== "gone";
        })
    );
    if (stranded.length > 0) {
      refuse("REQUIREMENT_HAS_CHECKS", "a check would serve no requirement that stands", 409, {
        checks: stranded.map(addressOf),
      });
    }
    given.rows = rows;
    given.revision = work.revision;
    const stateOf = (row: Held) => {
      if (!isProposal(row)) return "live" as const;
      return row.state === "settled" || row.state === "gone" ? row.state : ("proposed" as const);
    };
    return acted.map((row) => ({
      address: addressOf(row),
      revision: String(row.revision),
      state: stateOf(row),
    }));
  }

  const nodeOperations: Endpoint = {
    answer: (world, ask) => {
      const body = bodyOf(ask, ["ops"]);
      if (!Array.isArray(body.ops)) problem("NODE_OPERATION_INPUT", "ops must be a list", 400);
      if (isIssueClosed(world, key)) problem("ISSUE_CLOSED", `${key} is closed`, 409);
      const nodes = applyOps(world, conversation(world), body.ops as NodeOperation[]);
      return answers({ nodes } satisfies Result<"/api/v2/issues/{key}/node-operations", "post">);
    },
    method: "POST",
    path: "/api/v2/issues/{key}/node-operations",
  };

  const nodeState: Endpoint = {
    answer: (world, ask) => {
      const { id = "" } = named(nodeState, ask);
      const { state } = bodyOf(ask, ["state"]);
      if (
        state !== "live" &&
        state !== "gone" &&
        state !== "proposed" &&
        state !== "settled" &&
        state !== "overtaken"
      ) {
        return problem(
          "INVALID_ATTRIBUTE_VALUE",
          "state is none of live, gone, proposed, settled, overtaken",
          400
        );
      }
      const address = id.startsWith("dispatch://") ? id : `dispatch://${id}`;
      const given = conversation(world);
      const row = given.rows.find((each) => isProposal(each) && addressOf(each) === address);
      if (row === undefined) return problem("NOT_FOUND", `no node ${id} under ${key}`, 404);
      if (row.state === "gone") problem("NODE_GONE", `${address} is gone`, 409);
      if (state === "gone")
        problem("NODE_STATE_NOT_WRITABLE", `gone does not go on a ${row.kind}`, 409);
      if (state !== "settled" && state !== "proposed") {
        throw new UnmodelledRequest(`the fake models no state ${state} on a ${row.kind}`);
      }
      const previous = row.state === "settled" ? "settled" : "proposed";
      if (state === "settled" && previous !== "proposed") {
        problem("NODE_NOT_PROPOSED", `${address} is not proposed`, 409);
      }
      if (state !== previous) {
        row.state = state;
        bump(given, row);
      }
      const written: Result<"/api/v2/issues/{key}/nodes/{id}/state", "put"> = {
        node: { address, kind: row.kind, state, visibility: "project" },
        previous,
      };
      return answers(written);
    },
    method: "PUT",
    path: "/api/v2/issues/{key}/nodes/{id}/state",
  };

  const answerWrite: Endpoint = {
    answer: (world, ask) => {
      const row = heldRow(world, answerWrite, ask, "ask");
      const body = bodyOf(ask, ["selected", "text", "expected_edited_at", "expected_answer_at"]);
      if (row.resolution !== null) plain("ASK_CLOSED", "the ask is closed", 409);
      if (isIssueClosed(world, key)) {
        throw new UnmodelledRequest("the fake models no change of an answer on a closed issue");
      }
      const expected = body.expected_answer_at ?? null;
      if (row.answer !== null && expected === null) {
        plain(
          "ASK_CLOSED",
          "the ask is answered; send expected_answer_at to replace the answer",
          409
        );
      }
      if (expected !== null && expected !== row.answer?.at) {
        plain("ASK_ANSWER_CHANGED", "the answer changed since it was read", 409);
      }
      if ((body.expected_edited_at ?? null) !== row.editedAt) {
        plain("ASK_EDITED", "the ask changed since it was read", 409);
      }
      const selected = Array.isArray(body.selected) ? body.selected : [];
      const chosen = selected.filter((label): label is string => row.options.includes(label));
      if (chosen.length !== selected.length) {
        throw new UnmodelledRequest("an answer names a label the ask does not offer");
      }
      const at = now();
      row.answer = {
        at,
        by: world.signedInAs.login,
        firstAt: row.answer?.firstAt ?? at,
        selected: chosen,
        text: typeof body.text === "string" ? body.text : null,
      };
      const written: Result<"/api/v1/asks/{id}/answer", "post"> = {
        ...askRow(world, row),
        under: row.under,
      };
      return answers(written);
    },
    method: "POST",
    path: "/api/v1/asks/{id}/answer",
  };

  function advice(world: World) {
    return {
      issue_status: issueState(world, key)?.status ?? "triage",
      your_open_asks: [],
    };
  }

  function placePost(
    world: World,
    body: Record<string, unknown>,
    kind: "comment" | "ask",
    text: string
  ) {
    if (body.responds_to !== undefined)
      throw new UnmodelledRequest("the fake models no responds_to");
    const given = conversation(world);
    const under = readableUnder(given.rows, body.under, problem);
    const after = readableAfter(given.rows, under, body.after, problem);
    const above = byAddress(given.rows, under);
    const row = heldOf({
      author: person(world),
      id: randomUUID(),
      kind,
      madeAt: now(),
      options:
        kind === "ask" && Array.isArray(body.options)
          ? body.options.map((option) =>
              typeof option === "object" && option !== null && "label" in option
                ? words(option.label)
                : words(option)
            )
          : [],
      reply: kind === "comment" && (above?.kind === "ask" || above?.kind === "comment"),
      revision: 0,
      text,
      under,
    });
    bump(given, row);
    placeAfter(given.rows, row, under, after);
    return { row, rows: given.rows };
  }

  const commentWrite: Endpoint = {
    answer: (world, ask) => {
      const body = bodyOf(ask, ["body", "under", "after", "responds_to"]);
      const text = words(body.body);
      if (text === "") problem("INVALID_COMMENT", "a comment needs a body", 400);
      const { row, rows } = placePost(world, body, "comment", text);
      keepOnThread(world, rows, row);
      const written: Result<"/api/v2/issues/{key}/comments", "post"> = {
        ...commentOut(rows, row),
        advice: advice(world),
        ...(row.reply ? {} : { under: row.under }),
      };
      return answers(written, 201);
    },
    method: "POST",
    path: "/api/v2/issues/{key}/comments",
  };

  const askWrite: Endpoint = {
    answer: (world, ask) => {
      const body = bodyOf(ask, ["question", "under", "after", "responds_to", "options"]);
      if (isIssueClosed(world, key)) problem("ISSUE_CLOSED", `${key} is closed`, 409);
      const question = words(body.question);
      if (question === "") problem("INVALID_ASK", "an ask needs a question", 400);
      const { row } = placePost(world, body, "ask", question);
      const written: Result<"/api/v2/issues/{key}/asks", "post"> = {
        ...askWritten(world, row),
        advice: advice(world),
        under: row.under,
      };
      return answers(written, 201);
    },
    method: "POST",
    path: "/api/v2/issues/{key}/asks",
  };

  function ownedBy(world: World, row: Held, refuse: Refusal): void {
    if (row.author.kind !== "user" || row.author.id !== world.signedInAs.login) {
      refuse("NOT_AUTHOR", `${addressOf(row)} is not yours`, 403);
    }
  }

  function wordsRevision(row: Held, sent: unknown, refuse: Refusal): void {
    if (sent !== undefined && sent !== String(row.revision)) {
      refuse("NODE_CHANGED", `the words of ${addressOf(row)} changed`, 409, {
        current_words_revision: String(row.revision),
        node: addressOf(row),
      });
    }
  }

  const commentEdit: Endpoint = {
    answer: (world, ask) => {
      const row = heldRow(world, commentEdit, ask, "comment");
      const body = bodyOf(ask, ["body", "words_revision"]);
      ownedBy(world, row, plain);
      if (row.state === "deleted") plain("POST_DELETED", `${addressOf(row)} is deleted`, 409);
      wordsRevision(row, body.words_revision, plain);
      const text = words(body.body);
      if (text === "") plain("INVALID_COMMENT", "a comment needs a body", 400);
      const given = conversation(world);
      if (text !== row.text) {
        row.text = text;
        row.editedAt = now();
        bump(given, row);
      }
      const written: Result<"/api/v1/comments/{id}", "patch"> = {
        ...commentOut(given.rows, row),
        words_revision: String(row.revision),
      };
      return answers(written);
    },
    method: "PATCH",
    path: "/api/v1/comments/{id}",
  };

  const commentDelete: Endpoint = {
    answer: (world, ask) => {
      const row = heldRow(world, commentDelete, ask, "comment");
      if ((ask.body?.length ?? 0) > 0) bodyOf(ask, ["actor"]);
      ownedBy(world, row, problem);
      if (row.state === "deleted") problem("POST_DELETED", `${addressOf(row)} is deleted`, 409);
      const given = conversation(world);
      row.state = "deleted";
      row.removed = { at: now(), by: person(world) };
      bump(given, row);
      const { body_tree: _, ...left } = commentOut(given.rows, row);
      return answers(left satisfies Result<"/api/v2/comments/{id}", "delete">);
    },
    method: "DELETE",
    path: "/api/v2/comments/{id}",
  };

  const askEdit: Endpoint = {
    answer: (world, ask) => {
      const row = heldRow(world, askEdit, ask, "ask");
      const body = bodyOf(ask, ["question", "words_revision"]);
      if (askState(row) !== "open") problem("ASK_NOT_OPEN", `${addressOf(row)} is not open`, 409);
      if (isIssueClosed(world, key)) problem("ISSUE_CLOSED", `${key} is closed`, 409);
      wordsRevision(row, body.words_revision, problem);
      const question = words(body.question);
      if (question === "") problem("INVALID_ASK", "an ask needs a question", 400);
      if (question !== row.text) {
        row.text = question;
        row.editedAt = now();
        bump(conversation(world), row);
      }
      const written: Result<"/api/v2/asks/{id}", "patch"> = {
        ...askWritten(world, row),
        words_revision: String(row.revision),
      };
      return answers(written);
    },
    method: "PATCH",
    path: "/api/v2/asks/{id}",
  };

  const askResolve: Endpoint = {
    answer: (world, ask) => {
      const row = heldRow(world, askResolve, ask, "ask");
      const body = bodyOf(ask, ["kind", "reason"]);
      const reason = words(body.reason);
      if ((body.kind !== "retracted" && body.kind !== "resolved") || reason === "") {
        plain("INVALID_RESOLUTION", "kind is retracted or resolved, with a reason", 400);
      }
      if (isIssueClosed(world, key)) plain("ISSUE_CLOSED", `${key} is closed`, 409);
      if (askState(row) !== "open") plain("ASK_RESOLVED", `${addressOf(row)} is closed`, 409);
      const at = now();
      const by = person(world);
      row.resolution = { at, by, kind: String(body.kind), reason };
      if (body.kind === "retracted") {
        row.state = "withdrawn";
        row.removed = { at, by };
      }
      bump(conversation(world), row);
      const { last_reply: _, ...closed } = askRow(world, row);
      return answers(closed satisfies Result<"/api/v1/asks/{id}/resolve", "post">);
    },
    method: "POST",
    path: "/api/v1/asks/{id}/resolve",
  };

  const own = [
    onIssue(treeRead),
    onIssue(asksRead),
    onIssue(nodeOperations),
    onIssue(nodeState),
    onIssue(commentWrite),
    onIssue(askWrite),
    mine(referenceTargets, (world, ask) => {
      const refs = ask.query.getAll("ref");
      const rows = conversation(world).rows;
      return (
        refs.length > 0 && refs.every((ref) => ref === root || byAddress(rows, ref) !== undefined)
      );
    }),
    mine(referenceNode, (_world, ask) => nodeReference(ask) !== undefined),
    onRow(askRead, "ask"),
    onRow(answerWrite, "ask"),
    onRow(askEdit, "ask"),
    onRow(askResolve, "ask"),
    onRow(commentRead, "comment"),
    onRow(commentEdit, "comment"),
    onRow(commentDelete, "comment"),
  ];
  return [
    ...own,
    ...rest.filter(
      (shared) => !own.some((held) => held.method === shared.method && held.path === shared.path)
    ),
  ];
}

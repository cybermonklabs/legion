import { randomUUID } from "node:crypto";
import type { IssueTreeNode, NodeOperation } from "@legion/contracts/dispatch-api-v2";
import { isIdPrefix } from "@legion/contracts/dispatch-text-rules";

import type { Result } from "../../../web/src/api/paths";
import type { Actor, CommentWithTrees, IssueAskRow } from "../../../web/src/api/types";
import { compareTimestamps } from "../../../web/src/lib/timestamps";
import { markdownTree } from "../documents";
import {
  type Answer,
  type Ask,
  answers,
  type Endpoint,
  isJsonObject,
  jsonBody,
  named,
  problemAnswer,
  refusal,
  respond,
  singleQuery,
  UnmodelledQuery,
  UnmodelledRequest,
} from "../endpoint";
import {
  changeIssueState,
  heldIssue,
  isIssueClosed,
  issueState,
  scenarioIssue,
} from "../issue-state";
import type {
  AskThread,
  ConversationState as Conversation,
  ConversationNode as Held,
  ConversationProposal as Proposal,
  ConversationKind as RowKind,
  ThreadReply,
  World,
} from "../world";
import { issueAsksRead } from "./issues";
import { actor as actorOut, commentFields, questionFields } from "./threads";

export interface ConversationRow {
  readonly kind: RowKind;
  readonly id: string;
  readonly author: Actor;
  readonly text: string;
  readonly at: string;
  readonly under: string;
  readonly state?: Proposal;
  readonly options?: readonly string[];
  readonly readThrough?: string | null;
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

type Refusal = (code: string, detail: string, status: number, extra?: object) => never;

class Refused extends Error {
  constructor(readonly answer: Answer) {
    super("refused");
  }
}

const problem: Refusal = (code, detail, status, extra) => {
  throw new Refused(problemAnswer(code, detail, status, extra));
};

const plain: Refusal = (code, detail, status, extra = {}) => {
  const refused = refusal(code, detail, status);
  throw new Refused({ ...refused, body: { ...(refused.body as object), ...extra } });
};

function tree(text: string) {
  return text === "" ? { content: [], type: "doc" } : markdownTree(text);
}

function isProposal(row: Pick<Held, "kind">): boolean {
  return row.kind === "requirement" || row.kind === "check";
}

function now(): string {
  return new Date().toISOString();
}

function bodyOf(ask: Ask, allowed: readonly string[]): Record<string, unknown> {
  const read = jsonBody(ask);
  const extra = Object.keys(read).filter((name) => !allowed.includes(name));
  if (extra.length > 0) throw new UnmodelledRequest(`unmodelled field: ${extra.sort().join(", ")}`);
  return read;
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
    readThrough: null,
    closeWithdrew: false,
    resolution: null,
    serves: [],
    state: "live",
    ...given,
  };
}

interface ConversationRoute {
  readonly endpoint: Endpoint;
  readonly owns: (world: World, ask: Ask) => boolean;
}

function routeKey(endpoint: Endpoint): string {
  return `${endpoint.method} ${endpoint.path}`;
}

export function conversationEndpoints(
  owner: World,
  seeds: readonly ConversationSeed[],
  shared: readonly Endpoint[]
): readonly Endpoint[] {
  const routes = new Map<string, ConversationRoute[]>();
  for (const route of seeds.flatMap((seed) => conversationRoutes(owner, seed))) {
    const key = routeKey(route.endpoint);
    const group = routes.get(key);
    if (group === undefined) routes.set(key, [route]);
    else group.push(route);
  }
  const endpoints = [...routes.values()].map(([first, ...rest]): Endpoint => {
    if (first === undefined) throw new Error("Conversation route group is empty");
    const group = [first, ...rest];
    const fallback = shared.find((endpoint) => routeKey(endpoint) === routeKey(first.endpoint));
    const queries = new Set([
      ...group.flatMap(({ endpoint }) => endpoint.queries ?? []),
      ...(fallback?.queries ?? []),
    ]);
    return {
      ...first.endpoint,
      queries: [...queries],
      answer: (world, ask) => {
        const endpoint = group.find(({ owns }) => owns(world, ask))?.endpoint ?? fallback;
        const answer = respond(endpoint === undefined ? [] : [endpoint], world, ask);
        if ("unanswered" in answer) throw new UnmodelledRequest(answer.unanswered);
        return answer;
      },
    };
  });
  return [...endpoints, ...shared.filter((endpoint) => !routes.has(routeKey(endpoint)))];
}

function conversationRoutes(owner: World, seed: ConversationSeed): ConversationRoute[] {
  const { key } = seed.issue;
  const root = `dispatch://${key}`;
  const issue = heldIssue(owner, key);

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

  function close(given: Conversation, closedAt: string | null, closedBy: Actor | null): void {
    for (const row of given.rows) {
      if (
        closedAt !== null &&
        closedBy !== null &&
        row.kind === "ask" &&
        row.state === "live" &&
        askState(row) === "open"
      ) {
        row.resolution = {
          at: closedAt,
          by: closedBy,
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

  function addReply(given: Conversation, question: string, written: ThreadReply): void {
    tree(written.body);
    const row = heldOf({
      author: written.author,
      id: written.id,
      kind: "comment",
      madeAt: written.at,
      reply: true,
      revision: 0,
      text: written.body,
      under: addressOf({ kind: "ask", id: question }),
    });
    bump(given, row);
    placeAfter(given.rows, row, row.under, undefined);
  }

  function threadViews(given: Conversation): AskThread[] {
    return given.rows
      .filter((row) => row.kind === "ask")
      .map((row) => ({
        id: row.id,
        issue,
        author: row.author,
        at: row.madeAt,
        question: row.text,
        options: row.options,
        answer: row.answer,
        readThrough: row.readThrough,
        replies: repliesUnder(given.rows, row).map((reply) => ({
          id: reply.id,
          at: reply.madeAt,
          author: reply.author,
          body: reply.state === "deleted" ? "" : reply.text,
        })),
        ...(row.resolution === null
          ? {}
          : {
              resolution: {
                actor: row.resolution.by,
                at: row.resolution.at,
                kind: row.resolution.kind,
                reason: row.resolution.reason,
              },
            }),
      }));
  }

  function conversation(world: World): Conversation {
    const graph = world.conversations.get(key);
    if (graph === undefined) throw new UnmodelledRequest("Conversation absent from the world");
    return graph;
  }

  const seedRows = seed.rows.map((row, index) =>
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
      readThrough: row.readThrough ?? null,
      revision: index + 1,
      serves: [...(row.serves ?? [])],
      state: row.state ?? "live",
      text: row.text,
      under: row.under,
    })
  );
  for (const row of seedRows) {
    const above = byAddress(seedRows, row.under);
    row.reply = row.kind === "comment" && (above?.kind === "ask" || above?.kind === "comment");
  }
  const graph: Conversation = {
    rows: seedRows,
    revision: seedRows.length,
    threadViews,
    reply: addReply,
    close,
  };
  owner.conversations.set(key, graph);
  const state = issueState(owner, key);
  if (state?.status === "done") close(graph, state.closedAt, state.closedBy);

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
      ...questionFields(
        {
          at: row.madeAt,
          author: row.author,
          id: row.id,
          options: row.options,
          question: row.text,
        },
        key,
        tree
      ),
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
      edited_at: row.editedAt,
      last_reply: lastReply(conversation(world).rows, row),
      revision: row.revision,
      state: askState(row),
      waiting_on_person: owner.signedInAs.login,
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
      issue: { assignee: owner.signedInAs.login, key, title: seed.issue.title },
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
      ...commentFields(key, { at: row.madeAt, author: row.author, body, id: row.id }),
      ask_id: row.reply && above?.kind === "ask" ? above.id : null,
      body_tree: tree(body),
      deleted_at: row.state === "deleted" ? (row.removed?.at ?? null) : null,
      deleted_by: row.state === "deleted" && row.removed !== null ? actorOut(row.removed.by) : null,
      edited_at: row.editedAt,
      reply_to: row.reply && above?.kind === "comment" ? above.id : null,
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

  function route(endpoint: Endpoint, owns: ConversationRoute["owns"]): ConversationRoute {
    return {
      owns,
      endpoint: {
        ...endpoint,
        answer: (world, ask) => {
          try {
            if (ask.method === "GET") return endpoint.answer(world, ask);
            const before = conversation(world).revision;
            const answer = endpoint.answer(world, ask);
            if (answer.status < 300 && conversation(world).revision !== before) {
              changeIssueState(world, key, {});
            }
            return answer;
          } catch (error) {
            if (error instanceof Refused) return error.answer;
            throw error;
          }
        },
      },
    };
  }

  const onIssue = (endpoint: Endpoint) =>
    route(endpoint, (_world, ask) => named(endpoint, ask).key === key);

  const onRow = (endpoint: Endpoint, kind: RowKind) =>
    route(endpoint, (world, ask) => rowOf(world, kind, named(endpoint, ask).id) !== undefined);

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
      followers:
        row.author.kind === "session" ? [{ session_id: row.author.id, since: row.madeAt }] : [],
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
  const WHOLE_ID =
    /^(?:[0-9a-f]{32}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$/iu;

  function nodeReference(ask: Ask): { kind: "comment" | "ask"; id: string } | undefined {
    const to = ask.query.getAll("to");
    const view = ask.query.getAll("view");
    if (to.length !== 1 || view.length !== 1 || view[0] !== "node") return undefined;
    if ([...ask.query.keys()].some((name) => name !== "to" && name !== "view")) return undefined;
    const found = ROW_REFERENCE.exec(to[0] ?? "");
    if (found?.[1] !== key) return undefined;
    const [, , kind, id] = found;
    if ((kind !== "comment" && kind !== "ask") || id === undefined) return undefined;
    return WHOLE_ID.test(id) || isIdPrefix(id) ? { id, kind } : undefined;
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
    const revisions = new Map(given.rows.map((row) => [row.id, row.revision]));
    const work: Conversation = {
      ...given,
      rows: given.rows.map((row) => ({ ...row, fields: { ...row.fields } })),
    };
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
      const revision = revisions.get(row.id) ?? row.revision;
      if (op.revision !== undefined && isProposal(row) && op.revision !== String(revision)) {
        refuse("NODE_CHANGED", `${addressOf(row)} changed since revision ${op.revision}`, 409, {
          current_revision: String(revision),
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
        case "set": {
          let changed = false;
          for (const [name, value] of Object.entries(op.fields ?? {})) {
            if ((row.fields[name] ?? "") === value) continue;
            if (value === "") delete row.fields[name];
            else row.fields[name] = value;
            changed = true;
          }
          if (
            row.kind === "check" &&
            (row.fields.when ?? "before_merge") === "before_merge" &&
            words(row.fields.negative_control) === ""
          ) {
            refuse(
              "NEGATIVE_CONTROL_REQUIRED",
              `${place}: a before_merge check needs negative_control`,
              400
            );
          }
          if (op.serves !== undefined) {
            const serves = op.serves.map((name) => addressOf(target(name)));
            if (
              serves.length !== row.serves.length ||
              serves.some((name, index) => name !== row.serves[index])
            ) {
              row.serves = serves;
              changed = true;
            }
          }
          if (changed) bump(work, row);
          break;
        }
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
          else work.revision += 1;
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

  function isOperation(value: unknown): value is NodeOperation {
    if (!isJsonObject(value) || typeof value.op !== "string") return false;
    const strings = ["kind", "node", "revision", "text", "under", "after", "of"];
    if (strings.some((name) => value[name] !== undefined && typeof value[name] !== "string")) {
      return false;
    }
    const { fields, serves } = value;
    return (
      (fields === undefined ||
        (isJsonObject(fields) &&
          Object.values(fields).every((field) => typeof field === "string"))) &&
      (serves === undefined ||
        (Array.isArray(serves) && serves.every((ref) => typeof ref === "string")))
    );
  }

  const nodeOperations: Endpoint = {
    answer: (world, ask) => {
      const body = bodyOf(ask, ["ops"]);
      if (!Array.isArray(body.ops) || !body.ops.every(isOperation)) {
        return problem("NODE_OPERATION_INPUT", "ops must be a list of node operations", 400);
      }
      if (isIssueClosed(world, key)) problem("ISSUE_CLOSED", `${key} is closed`, 409);
      const nodes = applyOps(world, conversation(world), body.ops);
      return answers({ nodes } satisfies Result<"/api/v2/issues/{key}/node-operations", "post">);
    },
    method: "POST",
    path: "/api/v2/issues/{key}/node-operations",
  };

  const answerWrite: Endpoint = {
    answer: (world, ask) => {
      const row = heldRow(world, answerWrite, ask, "ask");
      const body = bodyOf(ask, ["selected", "text", "expected_edited_at", "expected_answer_at"]);
      if (row.resolution !== null) plain("ASK_RESOLVED", "the ask is resolved", 409);
      if (isIssueClosed(world, key)) {
        throw new UnmodelledRequest("the fake models no change of an answer on a closed issue");
      }
      const expected = body.expected_answer_at ?? null;
      if (row.answer !== null && expected !== null && row.answer.by !== world.signedInAs.login) {
        plain("NOT_ANSWERER", "only the person who answered can change that answer", 403);
      }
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
      const text = typeof body.text === "string" ? body.text : null;
      if (text !== null) tree(text);
      if (
        row.answer !== null &&
        text === row.answer.text &&
        chosen.length === row.answer.selected.length &&
        chosen.every((label, index) => label === row.answer?.selected[index])
      ) {
        return answers({ ...askRow(world, row), under: row.under });
      }
      const at = now();
      row.answer = {
        at,
        by: world.signedInAs.login,
        firstAt: row.answer?.firstAt ?? at,
        selected: chosen,
        text,
      };
      bump(conversation(world), row);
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
      const body = bodyOf(ask, [
        "question",
        "under",
        "after",
        "responds_to",
        "options",
        "kind",
        "multiple",
        "urgency",
      ]);
      if (
        (body.kind !== undefined && body.kind !== "question") ||
        (body.multiple !== undefined && body.multiple !== false) ||
        (body.urgency !== undefined && body.urgency !== "med")
      ) {
        throw new UnmodelledRequest(
          "the fixture models only single-choice questions with med urgency"
        );
      }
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

  return [
    onIssue(treeRead),
    onIssue(asksRead),
    onIssue(nodeOperations),
    onIssue(commentWrite),
    onIssue(askWrite),
    route(referenceTargets, (world, ask) => {
      const refs = ask.query.getAll("ref");
      const rows = conversation(world).rows;
      return (
        refs.length > 0 && refs.every((ref) => ref === root || byAddress(rows, ref) !== undefined)
      );
    }),
    route(referenceNode, (_world, ask) => nodeReference(ask) !== undefined),
    onRow(askRead, "ask"),
    onRow(answerWrite, "ask"),
    onRow(askEdit, "ask"),
    onRow(askResolve, "ask"),
    onRow(commentRead, "comment"),
    onRow(commentEdit, "comment"),
    onRow(commentDelete, "comment"),
  ];
}

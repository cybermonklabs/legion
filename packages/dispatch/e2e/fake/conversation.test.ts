import { afterEach, expect, test } from "bun:test";
import type { Endpoint } from "./endpoint";
import { issueState } from "./issue-state";
import {
  CONVERSATION_SPEC,
  conversationScenario,
  CONVERSATION_IDS as IDS,
  CONVERSATION_KEY as KEY,
} from "./scenarios/conversation";
import { type Fake, startFake } from "./server";
import type { World } from "./world";

interface Node {
  readonly author: readonly object[];
  readonly id: string;
  readonly made_at: string;
  readonly kind: string;
  readonly state: string;
  readonly text: string;
  readonly under?: string;
  readonly revision?: string;
  readonly words_revision?: string;
  readonly parent: { readonly id: string };
}

interface Running {
  readonly fake: Fake;
  readonly world: World;
}

const started: Fake[] = [];

afterEach(async () => {
  await Promise.all(started.splice(0).map((fake) => fake.stop()));
});

function launch(): Running {
  const { endpoints, world } = conversationScenario();
  return { fake: serve(endpoints, world), world };
}

function serve(endpoints: readonly Endpoint[], world: World): Fake {
  const fake = startFake({ endpoints, log: () => {}, world });
  started.push(fake);
  return fake;
}

async function read(running: Running, path: string): Promise<Response> {
  return fetch(`${running.fake.url}${path}`);
}

function send(running: Running, method: string, path: string, body: unknown): Promise<Response> {
  return fetch(`${running.fake.url}${path}`, {
    body: JSON.stringify(body),
    headers: { "content-type": "application/json", origin: running.fake.url },
    method,
  });
}

async function nodes(running: Running): Promise<Node[]> {
  const response = await read(running, `/api/v2/issues/${KEY}/tree?view=conversation`);
  expect(response.status).toBe(200);
  return ((await response.json()) as { nodes: Node[] }).nodes;
}

async function node(running: Running, id: string): Promise<Node | undefined> {
  return (await nodes(running)).find((each) => each.id === id);
}

function ops(running: Running, ...given: readonly object[]): Promise<Response> {
  return send(running, "POST", `/api/v2/issues/${KEY}/node-operations`, { ops: given });
}

async function refusal(response: Response): Promise<{ status: number; code: string }> {
  const body = (await response.json()) as { code: string };
  return { code: body.code, status: response.status };
}

function heldTheContract(running: Running, reads: number): void {
  expect(running.fake.unanswered).toEqual([]);
  expect(running.fake.offContract).toEqual([]);
  expect(running.fake.checked()).toBeGreaterThanOrEqual(reads);
}

const requirement = (id: string) => `dispatch://requirement/${id}`;
const check = (id: string) => `dispatch://check/${id}`;
const ask = (id: string) => `dispatch://${KEY}/ask/${id}`;
const comment = (id: string) => `dispatch://${KEY}/comment/${id}`;

test("the Conversation holds each row of the seed in tree order", async () => {
  const running = launch();

  const seen = (await nodes(running)).map((each) => [
    each.kind,
    each.id,
    each.state,
    each.parent.id,
  ]);

  expect(seen).toEqual([
    ["comment", IDS.personPost, "live", KEY],
    ["comment", IDS.agentReply, "live", IDS.personPost],
    ["comment", IDS.personReply, "live", IDS.agentReply],
    ["ask", IDS.answered, "live", KEY],
    ["requirement", IDS.proposed, "proposed", IDS.answered],
    ["check", IDS.proposedCheck, "proposed", IDS.proposed],
    ["requirement", IDS.settled, "settled", IDS.answered],
    ["check", IDS.settledCheck, "settled", IDS.settled],
    ["ask", IDS.open, "live", KEY],
  ]);
  heldTheContract(running, 1);
});

test("CORE-12 holds its own Conversation: its seeded question and the reply under it, apart from CORE-40's", async () => {
  const running = launch();
  const lease = "CORE-12";
  const question = "019a2c01-0000-7000-8000-000000000101";
  const reply = "019a2c01-0000-7000-8000-000000000111";
  const tree = async (key: string) => {
    const response = await read(running, `/api/v2/issues/${key}/tree?view=conversation`);
    expect({ key, status: response.status }).toEqual({ key, status: 200 });
    return ((await response.json()) as { nodes: Node[] }).nodes.map((each) => [
      each.kind,
      each.id,
      each.state,
      each.parent.id,
      each.text,
    ]);
  };

  expect(await tree(lease)).toEqual([
    [
      "ask",
      question,
      "live",
      lease,
      "The lease handover passed its checks. Ship it to the merge queue now?",
    ],
    ["comment", reply, "live", question, "CI is green on the final head."],
  ]);
  const post = await send(running, "POST", `/api/v2/issues/${lease}/comments`, {
    body: "Hand it over after the restart.",
    under: `dispatch://${lease}`,
  });
  expect(post.status).toBe(201);
  const { id } = (await post.json()) as { id: string };
  expect((await tree(lease)).map(([, each]) => each)).toEqual([question, reply, id]);
  expect((await nodes(running)).map((each) => each.id)).not.toContain(id);
  expect(await nodes(running)).toHaveLength(9);
  expect((await read(running, "/api/v2/issues/CORE-999999/tree?view=conversation")).status).toBe(
    501
  );
  expect(running.fake.unanswered).toEqual([
    "GET /api/v2/issues/CORE-999999/tree?view=conversation: no endpoint takes this request",
  ]);
  expect(running.fake.offContract).toEqual([]);
});

const LEASE = "CORE-12";
const LEASE_QUESTION = "019a2c01-0000-7000-8000-000000000101";
const LEASE_REPLY = "019a2c01-0000-7000-8000-000000000111";

interface Reply {
  readonly id: string;
  readonly ask_id: string | null;
  readonly author: { readonly id: string; readonly kind: string };
  readonly body: string;
  readonly created_at: string;
}

function as(
  running: Running,
  login: string,
  path: string,
  write?: { readonly body: unknown; readonly key?: string; readonly method?: string }
): Promise<Response> {
  const headers = new Headers({ cookie: `dispatch_fake_login=${login}`, origin: running.fake.url });
  if (write !== undefined) {
    headers.set("content-type", "application/json");
    headers.set("idempotency-key", write.key ?? crypto.randomUUID());
  }
  return fetch(`${running.fake.url}${path}`, {
    body: write === undefined ? undefined : JSON.stringify(write.body),
    headers,
    method: write === undefined ? "GET" : (write.method ?? "POST"),
  });
}

async function replyReads(running: Running, login: string, key: string, question: string) {
  const json = async (path: string) => {
    const response = await as(running, login, path);
    expect({ path, status: response.status }).toEqual({ path, status: 200 });
    return response.json();
  };
  const detail = (await json(`/api/v1/asks/${question}`)) as { replies: Reply[] };
  const lists = await Promise.all(
    ["", "?state=answered"].map(async (query) => {
      const rows = (await json(`/api/v1/issues/${key}/asks${query}`)) as {
        id: string;
        last_reply: { author: { id: string }; created_at: string } | null;
      }[];
      return rows.find((row) => row.id === question)?.last_reply;
    })
  );
  const comments = (await json(`/api/v1/issues/${key}/comments`)) as Reply[];
  const tree = (await json(`/api/v2/issues/${key}/tree?view=conversation`)) as { nodes: Node[] };
  return {
    comments: comments.filter((each) => each.ask_id === question).map((each) => each.id),
    detail: detail.replies,
    lists,
    tree: tree.nodes.map((each) => each.id),
  };
}

test("a reply to CORE-12's question reads the same in its detail, the asks list, the comment list and the tree, for each person, once", async () => {
  const running = launch();
  const before = await replyReads(running, "alice", LEASE, LEASE_QUESTION);
  const seeded = before.detail.find((each) => each.id === LEASE_REPLY);
  expect(before.detail.map((each) => each.id)).toEqual([LEASE_REPLY]);
  expect(before.lists.map((last) => [last?.author.id, last?.created_at])).toEqual([
    [seeded?.author.id, seeded?.created_at],
    [seeded?.author.id, seeded?.created_at],
  ]);

  const key = crypto.randomUUID();
  const body = { ask_id: LEASE_QUESTION, body: "Ship it once the canary is green." };
  const path = `/api/v1/issues/${LEASE}/comments`;
  const first = await as(running, "alice", path, { body, key });
  const again = await as(running, "alice", path, { body, key });
  expect([first.status, again.status, again.headers.get("idempotency-replayed")]).toEqual([
    201,
    201,
    "?1",
  ]);
  const written = (await first.json()) as Reply;
  expect(((await again.json()) as Reply).id).toBe(written.id);

  for (const login of ["alice", "bob"]) {
    const after = await replyReads(running, login, LEASE, LEASE_QUESTION);
    expect({ login, detail: after.detail.map((each) => each.id) }).toEqual({
      detail: [LEASE_REPLY, written.id],
      login,
    });
    const shown = after.detail.find((each) => each.id === written.id);
    expect([shown?.author.id, shown?.created_at, shown?.body]).toEqual([
      "alice",
      written.created_at,
      body.body,
    ]);
    expect(after.lists.map((last) => [last?.author.id, last?.created_at])).toEqual([
      ["alice", written.created_at],
      ["alice", written.created_at],
    ]);
    expect(after.comments).toEqual([LEASE_REPLY, written.id]);
    expect(after.tree).toEqual([LEASE_QUESTION, LEASE_REPLY, written.id]);
  }
  heldTheContract(running, 10);
});

test("a reply written in CORE-12's Conversation is the thread's reply in every read of every person", async () => {
  const running = launch();
  const post = await as(running, "alice", `/api/v2/issues/${LEASE}/comments`, {
    body: {
      body: "Hold it until the restart.",
      under: `dispatch://${LEASE}/ask/${LEASE_QUESTION}`,
    },
  });
  expect(post.status).toBe(201);
  const written = (await post.json()) as Reply;

  const after = await replyReads(running, "bob", LEASE, LEASE_QUESTION);
  expect(after.detail.map((each) => each.id)).toEqual([LEASE_REPLY, written.id]);
  expect(after.lists.map((last) => [last?.author.id, last?.created_at])).toEqual([
    ["alice", written.created_at],
    ["alice", written.created_at],
  ]);
  expect(after.comments).toEqual([LEASE_REPLY, written.id]);
  expect(after.tree).toEqual([LEASE_QUESTION, LEASE_REPLY, written.id]);
  heldTheContract(running, 5);
});

test("CORE-12's question keeps its shell follower in Conversation detail", async () => {
  const running = launch();
  const response = await as(running, "bob", `/api/v1/asks/${LEASE_QUESTION}`);

  expect(response.status).toBe(200);
  expect(await response.json()).toMatchObject({
    ask: { id: LEASE_QUESTION },
    followers: [{ session_id: "01a2c0de-0000-7000-8000-000000000001", since: expect.any(String) }],
  });
  heldTheContract(running, 1);
});

interface TreeJSON {
  readonly type: string;
  readonly text?: string;
  readonly marks?: readonly { readonly type: string }[];
  readonly content?: readonly TreeJSON[];
}

function runs(tree: TreeJSON | undefined): [string, string[]][] {
  if (tree === undefined) return [];
  if (tree.type === "text") return [[tree.text ?? "", (tree.marks ?? []).map((mark) => mark.type)]];
  return (tree.content ?? []).flatMap(runs);
}

async function replyTrees(running: Running, login: string, reply: string) {
  const json = async (path: string) => {
    const response = await as(running, login, path);
    expect({ path, status: response.status }).toEqual({ path, status: 200 });
    return response.json();
  };
  const detail = (await json(`/api/v1/asks/${LEASE_QUESTION}`)) as {
    replies: (Reply & { body_tree?: TreeJSON })[];
  };
  const tree = (await json(`/api/v2/issues/${LEASE}/tree?view=conversation`)) as {
    nodes: (Node & { text_tree?: TreeJSON })[];
  };
  const inDetail = detail.replies.find((each) => each.id === reply)?.body_tree;
  const inTree = tree.nodes.find((each) => each.id === reply)?.text_tree;
  return {
    blocks: [inDetail, inTree].map((each) => each?.content?.map((block) => block.type)),
    runs: [runs(inDetail), runs(inTree)],
  };
}

test("a reply saved under CORE-12's question keeps its Markdown in the trees every person reads back", async () => {
  const running = launch();
  const inbox = await as(running, "alice", `/api/v1/issues/${LEASE}/comments`, {
    body: { ask_id: LEASE_QUESTION, body: "Hold it, **wait** for the canary." },
  });
  const page = await as(running, "alice", `/api/v2/issues/${LEASE}/comments`, {
    body: {
      body: "Then ship it to the `merge` queue.",
      under: `dispatch://${LEASE}/ask/${LEASE_QUESTION}`,
    },
  });
  expect([inbox.status, page.status]).toEqual([201, 201]);
  const held = (await inbox.json()) as Reply;
  const written = (await page.json()) as Reply & { body_tree: TreeJSON };
  const bold = [
    ["Hold it, ", []],
    ["wait", ["strong"]],
    [" for the canary.", []],
  ];
  const code = [
    ["Then ship it to the ", []],
    ["merge", ["inlineCode"]],
    [" queue.", []],
  ];
  const paragraphs = [["paragraph"], ["paragraph"]];

  const seen: Record<string, unknown> = { written: runs(written.body_tree) };
  for (const login of ["alice", "bob"]) {
    seen[login] = {
      held: await replyTrees(running, login, held.id),
      written: await replyTrees(running, login, written.id),
    };
  }
  const read = {
    held: { blocks: paragraphs, runs: [bold, bold] },
    written: { blocks: paragraphs, runs: [code, code] },
  };
  expect(seen).toEqual({ alice: read, bob: read, written: code });
  heldTheContract(running, 10);
});

test("the legacy graph comment list preserves Markdown, edits and deletions", async () => {
  const running = launch();
  const list = `/api/v1/issues/${LEASE}/comments`;
  const post = await as(running, "alice", list, {
    body: { ask_id: LEASE_QUESTION, body: "Hold it, **wait**." },
  });
  expect(post.status).toBe(201);
  const { id } = (await post.json()) as Reply;
  const readReply = async () => {
    const response = await as(running, "bob", list);
    expect(response.status).toBe(200);
    const replies = (await response.json()) as (Reply & { body_tree?: TreeJSON })[];
    const reply = replies.find((each) => each.id === id);
    expect(reply).toBeDefined();
    return { reply, text: runs(reply?.body_tree) };
  };

  const written = await readReply();
  const edit = await as(running, "alice", `/api/v1/comments/${id}`, {
    body: { body: "Then **ship**." },
    method: "PATCH",
  });
  expect(edit.status).toBe(200);
  const { edited_at: editedAt } = (await edit.json()) as { edited_at: string };
  expect(editedAt).toEqual(expect.any(String));
  const edited = await readReply();
  const remove = await as(running, "alice", `/api/v2/comments/${id}`, {
    body: {},
    method: "DELETE",
  });
  expect(remove.status).toBe(200);
  const { deleted_at: deletedAt } = (await remove.json()) as { deleted_at: string };
  expect(deletedAt).toEqual(expect.any(String));
  const deleted = await readReply();

  expect({ deleted, edited, written }).toMatchObject({
    deleted: {
      reply: {
        body: "",
        deleted_at: deletedAt,
        deleted_by: { id: "alice", kind: "user", proven: true },
        edited_at: editedAt,
        id,
      },
      text: [],
    },
    edited: {
      reply: { body: "Then **ship**.", deleted_at: null, edited_at: editedAt, id },
      text: [
        ["Then ", []],
        ["ship", ["strong"]],
        [".", []],
      ],
    },
    written: {
      reply: { body: "Hold it, **wait**.", deleted_at: null, edited_at: null, id },
      text: [
        ["Hold it, ", []],
        ["wait", ["strong"]],
        [".", []],
      ],
    },
  });
  heldTheContract(running, 6);
});

test("a plain reply under CORE-12's question reads back as one paragraph of its own words", async () => {
  const running = launch();
  const words = "Ship it once the canary is green.";
  const post = await as(running, "alice", `/api/v1/issues/${LEASE}/comments`, {
    body: { ask_id: LEASE_QUESTION, body: words },
  });
  expect(post.status).toBe(201);
  const { id } = (await post.json()) as Reply;

  expect(await replyTrees(running, "bob", id)).toEqual({
    blocks: [["paragraph"], ["paragraph"]],
    runs: [[[words, []]], [[words, []]]],
  });
  expect(await replyTrees(running, "bob", LEASE_REPLY)).toEqual({
    blocks: [["paragraph"], ["paragraph"]],
    runs: [[["CI is green on the final head.", []]], [["CI is green on the final head.", []]]],
  });
  heldTheContract(running, 4);
});

test("a post whose Markdown the editor cannot read is left unanswered, and the tree reads on without it", async () => {
  const running = launch();
  const before = await nodes(running);
  const post = await send(running, "POST", `/api/v2/issues/${KEY}/comments`, {
    body: ":::note\nKeep the log short.\n:::",
    under: `dispatch://${KEY}`,
  });

  expect(post.status).toBe(501);
  expect(await nodes(running)).toEqual(before);
  expect(running.fake.unanswered).toHaveLength(1);
  expect(running.fake.unanswered[0]).toStartWith(
    `POST /api/v2/issues/${KEY}/comments: the editor reads no document from a text`
  );
});

test("an unanswered rich-block answer leaves the Conversation tree readable and intact", async () => {
  const running = launch();
  const before = await nodes(running);
  const path = `/api/v1/asks/${IDS.open}/answer`;
  const answer = await send(running, "POST", path, {
    selected: ["A week"],
    text: ":::note\nKeep the log short.\n:::",
  });

  expect(await refusal(answer)).toEqual({ code: "FAKE_UNANSWERED", status: 501 });
  expect(await nodes(running)).toEqual(before);
  expect(running.fake.unanswered).toEqual([
    expect.stringContaining(`POST ${path}: the editor reads no document from a text`),
  ]);
  expect(running.fake.offContract).toEqual([]);
});

test("CORE-12's thread in alice's Inbox carries its spec's approval gate, as the issue read does, and an unread row none", async () => {
  const running = launch();
  const json = async (path: string) => {
    const response = await as(running, "alice", path);
    expect({ path, status: response.status }).toEqual({ path, status: 200 });
    return response.json();
  };
  type Row = { readonly thread_id: string; readonly approval_gate?: unknown };
  const issue = (await json(`/api/v1/issues/${LEASE}?referenced_by_count=none`)) as {
    approval_gate: unknown;
  };
  const replies = (await json("/api/v1/me/replies?state=inbox")) as { rows: Row[] };
  const inbox = (await json("/api/v2/me/inbox")) as { items: { thread: Row }[] };
  await as(running, "bob", `/api/v1/issues/${LEASE}/comments`, {
    body: { ask_id: LEASE_QUESTION, body: "Merged." },
  });
  const unread = (await json("/api/v1/me/replies?state=unread")) as { rows: Row[] };
  const lease = (rows: readonly Row[]) => rows.find((row) => row.thread_id === LEASE_QUESTION);
  const unreadRow = lease(unread.rows);
  const gate = [
    {
      approval: { carries_version: null, latest_version: 1, state: "draft" },
      artifact_id: "019a2c01-0000-7000-8000-00000000d012",
    },
  ];

  expect({
    inbox: lease(inbox.items.map((item) => item.thread))?.approval_gate,
    issue: issue.approval_gate,
    replies: lease(replies.rows)?.approval_gate,
    unread: unreadRow === undefined ? "no row" : "approval_gate" in unreadRow,
  }).toEqual({ inbox: gate, issue: gate, replies: gate, unread: false });
  heldTheContract(running, 5);
});

test("a write in CORE-40's Conversation shows in the next read of another person", async () => {
  const running = launch();
  const post = await as(running, "alice", `/api/v2/issues/${KEY}/comments`, {
    body: { body: "The log needs a key.", under: `dispatch://${KEY}` },
  });
  expect(post.status).toBe(201);
  const { id } = (await post.json()) as { id: string };
  const tree = await as(running, "bob", `/api/v2/issues/${KEY}/tree?view=conversation`);
  const seen = ((await tree.json()) as { nodes: Node[] }).nodes.map((each) => each.id);
  expect(seen).toContain(id);
  heldTheContract(running, 2);
});

test("each read the issue's tabs make holds the contract", async () => {
  const running = launch();
  const paths = [
    `/api/v2/issues/${KEY}/tree?view=conversation`,
    `/api/v1/issues/${KEY}/asks?state=all`,
    `/api/v1/issues/${KEY}/asks?state=open`,
    `/api/v1/issues/${KEY}/asks?state=all&document=${CONVERSATION_SPEC}&include_issue_open=1`,
    `/api/v1/asks/${IDS.answered}`,
    `/api/v1/asks/${IDS.open}`,
    `/api/v1/comments/${IDS.personPost}`,
    `/api/v2/issues/${KEY}/subscribers`,
    `/api/v1/issues/${KEY}/handoffs`,
    `/api/v1/issues/${KEY}/results?results=standing&comparisons=none`,
    `/api/v1/issues/${KEY}/coverage`,
    `/api/v1/issues/${KEY}/decisions?view=spec-marks`,
    "/api/v1/projects/CORE/architecture-sources",
    `/api/v1/artifacts/${CONVERSATION_SPEC}/text`,
    `/api/v2/artifacts/${CONVERSATION_SPEC}?include=blocks`,
    `/api/v1/me/documents/${CONVERSATION_SPEC}/read`,
    `/api/v1/reference-reads?read=${encodeURIComponent(`/api/v1/asks/${IDS.open}`)}`,
  ];

  const statuses = await Promise.all(
    paths.map(async (path) => [path, (await read(running, path)).status])
  );

  expect(statuses).toEqual(paths.map((path) => [path, 200]));
  heldTheContract(running, paths.length);
});

test("the comment reads of the issue answer empty lists, while the plain decisions read and an unknown issue stay unanswered and named in the report", async () => {
  const running = launch();
  const comments = `/api/v1/issues/${KEY}/comments`;
  const unknown = "/api/v1/issues/CORE-999999/comments";

  for (const path of [comments, `${comments}?artifact=${CONVERSATION_SPEC}`]) {
    const answer = await read(running, path);
    expect({ body: await answer.json(), path, status: answer.status }).toEqual({
      body: [],
      path,
      status: 200,
    });
  }
  const page = await read(
    running,
    `${comments}?artifact=${CONVERSATION_SPEC}&limit=100&order=activity`
  );
  expect({ body: await page.json(), status: page.status }).toEqual({
    body: { before: null, remaining: 0, threads: [] },
    status: 200,
  });
  expect((await read(running, `/api/v1/issues/${KEY}/decisions`)).status).toBe(501);
  expect((await read(running, unknown)).status).toBe(501);

  expect(running.fake.unanswered).toEqual([
    `GET /api/v1/issues/${KEY}/decisions: the fixture does not model full Decisions for this issue`,
    `GET ${unknown}: issue absent from the fixture`,
  ]);
});

test("the scenario lists one endpoint for each method and path, so it hides no shared endpoint", () => {
  const endpoints = [...new Set(conversationScenario().endpoints)];
  const seen = endpoints.map(({ method, path }) => `${method} ${path}`);

  expect(seen.filter((entry, at) => seen.indexOf(entry) !== at)).toEqual([]);
  expect(seen.filter((entry) => entry === "GET /api/v1/issues/{key}/asks")).toHaveLength(1);
});

test("the spec's read mark is kept and read back", async () => {
  const running = launch();
  const path = `/api/v1/me/documents/${CONVERSATION_SPEC}/read`;

  const marked = await send(running, "PUT", path, { version: 1 });
  const refused = await send(running, "PUT", path, { version: -1 });

  expect(marked.status).toBe(200);
  expect(await refusal(refused)).toEqual({ code: "INVALID_STATE", status: 400 });
  expect(await (await read(running, path)).json()).toMatchObject({
    artifact_id: CONVERSATION_SPEC,
    version: 1,
  });
  heldTheContract(running, 2);
});

test("the asks read lists each question, and state=open the open one alone", async () => {
  const running = launch();

  const all = (await (await read(running, `/api/v1/issues/${KEY}/asks?state=all`)).json()) as {
    id: string;
  }[];
  const open = (await (await read(running, `/api/v1/issues/${KEY}/asks?state=open`)).json()) as {
    id: string;
  }[];

  expect(all.map((row) => row.id)).toEqual([IDS.answered, IDS.open]);
  expect(open.map((row) => row.id)).toEqual([IDS.open]);
});

test("a post and a question land where the page put them in the next tree read", async () => {
  const running = launch();

  const post = await send(running, "POST", `/api/v2/issues/${KEY}/comments`, {
    after: comment(IDS.personPost),
    body: "Keep the colours the terminal uses.",
    under: `dispatch://${KEY}`,
  });
  const question = await send(running, "POST", `/api/v2/issues/${KEY}/asks`, {
    question: "Should the log show sizes?",
    under: comment(IDS.personPost),
  });

  expect([post.status, question.status]).toEqual([201, 201]);
  const posted = (await post.json()) as { id: string };
  const asked = (await question.json()) as { id: string };
  const order = (await nodes(running)).map((each) => [each.id, each.parent.id]);
  expect(order.slice(0, 5)).toEqual([
    [IDS.personPost, KEY],
    [IDS.agentReply, IDS.personPost],
    [IDS.personReply, IDS.agentReply],
    [asked.id, IDS.personPost],
    [posted.id, KEY],
  ]);
  heldTheContract(running, 3);
});

test("an answer shows in the next read, and a second answer needs the first one's time", async () => {
  const running = launch();

  const answered = await send(running, "POST", `/api/v1/asks/${IDS.open}/answer`, {
    selected: ["A week"],
  });
  const again = await send(running, "POST", `/api/v1/asks/${IDS.open}/answer`, {
    selected: ["A day"],
  });

  expect(answered.status).toBe(200);
  expect(await refusal(again)).toEqual({ code: "ASK_CLOSED", status: 409 });
  const after = (await (
    await read(running, `/api/v1/issues/${KEY}/asks?state=open`)
  ).json()) as unknown[];
  expect(after).toEqual([]);
  const tree = (await node(running, IDS.open)) as Node & { answer?: { selected: string[] } };
  expect(tree.answer?.selected).toEqual(["A week"]);
  expect(tree.words_revision).toBeUndefined();
  heldTheContract(running, 3);
});

test("a second person cannot replace Alice's answer even at its current timestamp", async () => {
  const running = launch();
  const path = `/api/v1/asks/${IDS.open}/answer`;
  const first = await as(running, "alice", path, { body: { selected: ["A week"] } });
  expect(first.status).toBe(200);
  const { answer } = (await first.json()) as { answer: { at: string } };
  expect(answer.at).toEqual(expect.any(String));
  const stale = new Date(Date.parse(answer.at) - 1000).toISOString();
  const staleEdit = await as(running, "bob", path, {
    body: { expected_answer_at: stale, expected_edited_at: answer.at, selected: ["A day"] },
  });
  const staleAnswer = await as(running, "bob", path, {
    body: { expected_answer_at: stale, selected: ["A day"] },
  });
  expect(await Promise.all([refusal(staleEdit), refusal(staleAnswer)])).toEqual([
    { code: "ASK_EDITED", status: 409 },
    { code: "ASK_ANSWER_CHANGED", status: 409 },
  ]);

  const replacement = await as(running, "bob", path, {
    body: { expected_answer_at: answer.at, selected: ["A day"] },
  });
  expect(await refusal(replacement)).toEqual({ code: "NOT_ANSWERER", status: 403 });
  expect(await node(running, IDS.open)).toMatchObject({
    answer: { at: answer.at, by: { id: "alice", kind: "user" }, selected: ["A week"] },
  });
  heldTheContract(running, 5);
});

test("a node operation writes text, a move, a settle and a new requirement", async () => {
  const running = launch();
  const before = (await node(running, IDS.proposed)) as Node;

  const written = await ops(
    running,
    {
      node: requirement(IDS.proposed),
      op: "text",
      revision: before.revision,
      text: "A failed run stays first.",
    },
    { node: requirement(IDS.proposed), op: "settle" },
    { node: ask(IDS.open), op: "move", under: comment(IDS.personPost) },
    {
      kind: "requirement",
      op: "create",
      text: "The log keeps a finished run a week.",
      under: ask(IDS.answered),
    }
  );

  expect(written.status).toBe(200);
  const answer = (await written.json()) as { nodes: { address: string; state: string }[] };
  expect(answer.nodes.map((each) => each.state)).toEqual(["settled", "settled", "live", "settled"]);
  const tree = await nodes(running);
  const proposed = tree.find((each) => each.id === IDS.proposed);
  expect([proposed?.text, proposed?.state]).toEqual(["A failed run stays first.", "settled"]);
  const made = tree.find((each) => each.text === "The log keeps a finished run a week.");
  expect(made?.parent.id).toBe(IDS.answered);
  const roots = tree.filter((each) => each.parent.id === KEY).map((each) => each.id);
  expect(roots).toEqual([IDS.personPost, IDS.answered]);
  expect(tree.find((each) => each.id === IDS.open)?.parent.id).toBe(IDS.personPost);
  heldTheContract(running, 3);
});

test("the page edits a check's words and fails-when field at one revision", async () => {
  const running = launch();
  const before = await node(running, IDS.proposedCheck);
  const revision = before?.revision;
  expect(revision).toEqual(expect.any(String));

  const address = check(IDS.proposedCheck);
  const text = "Open a log with two failed runs and check the first line.";
  const negative = "Put a successful run first and check that the assertion fails.";
  const update = await ops(
    running,
    { node: address, op: "text", revision, text },
    { fields: { negative_control: negative }, node: address, op: "set", revision }
  );

  expect(update.status).toBe(200);
  const after = await node(running, IDS.proposedCheck);
  expect(after).toMatchObject({
    attributes: { negative_control: negative, when: "before_merge" },
    revision: expect.any(String),
    state: "proposed",
    text,
  });
  expect(after?.revision).not.toBe(revision);
  expect(await update.json()).toEqual({
    nodes: [
      { address, revision: after?.revision, state: "proposed" },
      { address, revision: after?.revision, state: "proposed" },
    ],
  });
  heldTheContract(running, 3);
});

test("a stale revision is refused with NODE_CHANGED and writes nothing of the batch", async () => {
  const running = launch();

  const stale = await ops(
    running,
    { node: requirement(IDS.settled), op: "text", text: "Written first." },
    { node: requirement(IDS.proposed), op: "settle", revision: "1" }
  );

  expect(await refusal(stale)).toEqual({ code: "NODE_CHANGED", status: 409 });
  expect((await node(running, IDS.settled))?.text).toBe(
    "Each line of the log names what moved and where it went."
  );
  expect((await node(running, IDS.proposed))?.state).toBe("proposed");
  heldTheContract(running, 3);
});

test("a failed batch leaves the check's nested fields and revision intact", async () => {
  const running = launch();
  const before = await node(running, IDS.proposedCheck);
  const original = "Sort the runs by time alone: the failed run is not first, and the check fails.";
  expect(before).toMatchObject({
    attributes: { negative_control: original, when: "before_merge" },
  });
  expect(before?.revision).toEqual(expect.any(String));

  const write = await ops(
    running,
    {
      fields: { negative_control: "Replace the failure condition before the batch aborts." },
      node: check(IDS.proposedCheck),
      op: "set",
      revision: before?.revision,
    },
    { node: requirement(IDS.proposed), op: "settle", revision: "stale" }
  );

  expect(await refusal(write)).toEqual({ code: "NODE_CHANGED", status: 409 });
  expect(await node(running, IDS.proposedCheck)).toEqual(before);
  heldTheContract(running, 3);
});

test("a before-merge check cannot lose its fails-when field", async () => {
  const running = launch();
  const write = await ops(running, {
    fields: { negative_control: "" },
    node: check(IDS.proposedCheck),
    op: "set",
  });

  expect(await refusal(write)).toEqual({ code: "NEGATIVE_CONTROL_REQUIRED", status: 400 });
  expect(await node(running, IDS.proposedCheck)).toMatchObject({
    attributes: {
      negative_control:
        "Sort the runs by time alone: the failed run is not first, and the check fails.",
      when: "before_merge",
    },
  });
  heldTheContract(running, 2);
});

test("a null operation is refused without changing the tree", async () => {
  const running = launch();
  const before = await nodes(running);
  const write = await send(running, "POST", `/api/v2/issues/${KEY}/node-operations`, {
    ops: [{ node: requirement(IDS.proposed), op: "settle" }, null],
  });

  expect(write.status).toBe(400);
  expect(await nodes(running)).toEqual(before);
  heldTheContract(running, 3);
});

test("a requirement with a standing check is not removed alone, and removing both rejects them", async () => {
  const running = launch();

  const alone = await ops(running, { node: requirement(IDS.proposed), op: "delete" });
  const both = await ops(
    running,
    { node: check(IDS.proposedCheck), op: "delete" },
    { node: requirement(IDS.proposed), op: "delete" }
  );

  expect(await refusal(alone)).toEqual({ code: "REQUIREMENT_HAS_CHECKS", status: 409 });
  expect(both.status).toBe(200);
  const tree = await nodes(running);
  expect(tree.filter((each) => each.state === "rejected").map((each) => each.id)).toEqual([
    IDS.proposed,
    IDS.proposedCheck,
  ]);
  heldTheContract(running, 3);
});

test("the page's settle operation settles a proposal and refuses a second settle", async () => {
  const running = launch();
  const settle = { node: requirement(IDS.proposed), op: "settle" };
  const accepted = await ops(running, settle);
  const repeated = await ops(running, settle);

  expect(accepted.status).toBe(200);
  expect(await refusal(repeated)).toEqual({ code: "NODE_NOT_PROPOSED", status: 409 });
  expect((await node(running, IDS.proposed))?.state).toBe("settled");
  heldTheContract(running, 3);
});

test("the unused node state route leaves the proposal intact and reports the request", async () => {
  const running = launch();
  const path = `/api/v2/issues/${KEY}/nodes/${encodeURIComponent(requirement(IDS.proposed))}/state`;

  expect((await send(running, "PUT", path, { state: "settled" })).status).toBe(501);
  expect((await node(running, IDS.proposed))?.state).toBe("proposed");
  expect(running.fake.unanswered).toEqual([`PUT ${path}: no endpoint takes this request`]);
  expect(running.fake.offContract).toEqual([]);
});

test("a post's words change, a stale words revision is refused, and a removed post leaves its reply", async () => {
  const running = launch();
  const before = (await node(running, IDS.personPost)) as Node;

  const edited = await send(running, "PATCH", `/api/v1/comments/${IDS.personPost}`, {
    body: "The sync log is hard to read.",
    words_revision: before.words_revision,
  });
  const stale = await send(running, "PATCH", `/api/v1/comments/${IDS.personPost}`, {
    body: "Again.",
    words_revision: before.words_revision,
  });
  const removed = await fetch(`${running.fake.url}/api/v2/comments/${IDS.personReply}`, {
    headers: { origin: running.fake.url },
    method: "DELETE",
  });
  const removedRoot = await fetch(`${running.fake.url}/api/v2/comments/${IDS.personPost}`, {
    headers: { origin: running.fake.url },
    method: "DELETE",
  });

  expect(edited.status).toBe(200);
  expect(await refusal(stale)).toEqual({ code: "NODE_CHANGED", status: 409 });
  expect([removed.status, removedRoot.status]).toEqual([200, 200]);
  const tree = await nodes(running);
  expect(tree.find((each) => each.id === IDS.personPost)).toMatchObject({
    state: "deleted",
    text: "",
  });
  expect(tree.some((each) => each.id === IDS.personReply)).toBe(false);
  expect(tree.find((each) => each.id === IDS.agentReply)?.parent.id).toBe(IDS.personPost);
  heldTheContract(running, 4);
});

test("a question taken back is withdrawn and drops out of the tree", async () => {
  const running = launch();

  const edited = await send(running, "PATCH", `/api/v2/asks/${IDS.open}`, {
    question: "How long should a run stay?",
  });
  const retracted = await send(running, "POST", `/api/v1/asks/${IDS.open}/resolve`, {
    kind: "retracted",
    reason: "Asked on the wrong issue.",
  });

  expect([edited.status, retracted.status]).toEqual([200, 200]);
  expect(await node(running, IDS.open)).toBeUndefined();
  heldTheContract(running, 3);
});

test("undo remakes a retracted question with its kind, multiple flag, urgency and place", async () => {
  const running = launch();
  const path = `/api/v2/issues/${KEY}/asks`;
  const place = { after: comment(IDS.personPost), under: `dispatch://${KEY}` };
  const question = "Should the log show sizes?";
  const options = [{ label: "Show them" }, { label: "Hide them" }];
  const first = await send(running, "POST", path, { ...place, options, question });
  expect(first.status).toBe(201);
  const { id } = (await first.json()) as { id: string };

  const retracted = await send(running, "POST", `/api/v1/asks/${id}/resolve`, {
    kind: "retracted",
    reason: "Taken back.",
  });
  expect(retracted.status).toBe(200);
  expect(await node(running, id)).toBeUndefined();

  const remade = await send(running, "POST", path, {
    ...place,
    kind: "question",
    multiple: false,
    options,
    question,
    urgency: "med",
  });
  expect(remade.status).toBe(201);
  const { id: remadeId } = (await remade.json()) as { id: string };
  expect(remadeId).not.toBe(id);
  const detail = await read(running, `/api/v1/asks/${remadeId}`);
  expect(detail.status).toBe(200);
  expect(await detail.json()).toMatchObject({
    ask: { kind: "question", multiple: false, options, question, state: "open", urgency: "med" },
  });
  const roots = (await nodes(running)).filter((row) => row.parent.id === KEY);
  expect(roots.map((row) => row.id)).toEqual([IDS.personPost, remadeId, IDS.answered, IDS.open]);
  heldTheContract(running, 6);
});

function setStatus(running: Running, status: string): Promise<Response> {
  return send(running, "PATCH", `/api/v1/issues/${KEY}`, { status });
}

test("a closed issue refuses a question and a node operation, and takes a post", async () => {
  const running = launch();
  expect((await setStatus(running, "done")).status).toBe(200);

  const question = await send(running, "POST", `/api/v2/issues/${KEY}/asks`, {
    question: "Reopen?",
    under: `dispatch://${KEY}`,
  });
  const operation = await ops(running, { node: requirement(IDS.proposed), op: "settle" });
  const post = await send(running, "POST", `/api/v2/issues/${KEY}/comments`, {
    body: "Closed for now.",
    under: `dispatch://${KEY}`,
  });

  expect(await refusal(question)).toEqual({ code: "ISSUE_CLOSED", status: 409 });
  expect(await refusal(operation)).toEqual({ code: "ISSUE_CLOSED", status: 409 });
  expect(post.status).toBe(201);
  const tree = (await (
    await read(running, `/api/v2/issues/${KEY}/tree?view=conversation`)
  ).json()) as {
    may_write: boolean;
    nodes: Node[];
  };
  expect(tree.may_write).toBe(false);
  expect(tree.nodes.at(-1)?.text).toBe("Closed for now.");
  heldTheContract(running, 5);
});

test("Alice's close withdraws the question in Bob's first read, and reopening opens it again", async () => {
  const running = launch();
  const openAsks = async () =>
    (
      (await (await read(running, `/api/v1/issues/${KEY}/asks?state=open`)).json()) as {
        id: string;
      }[]
    ).map((row) => row.id);

  const close = await as(running, "alice", `/api/v1/issues/${KEY}`, {
    body: { status: "done" },
    method: "PATCH",
  });
  expect(close.status).toBe(200);
  const firstRead = await as(running, "bob", `/api/v2/issues/${KEY}/tree?view=conversation`);
  expect(firstRead.status).toBe(200);
  const { nodes: closedTree } = (await firstRead.json()) as {
    nodes: (Node & { resolution?: { kind: string; reason: string; by: { id: string } } })[];
  };
  const closed = closedTree.find((row) => row.id === IDS.open);
  const whileClosed = await openAsks();
  const answer = await send(running, "POST", `/api/v1/asks/${IDS.open}/answer`, {
    selected: ["A day"],
  });
  await setStatus(running, "backlog");
  const reopened = (await node(running, IDS.open)) as Node & { resolution?: unknown };

  expect(closed?.resolution).toMatchObject({
    by: { id: "alice", kind: "user" },
    kind: "withdrawn",
    reason: `Withdrawn by the close of ${KEY}.`,
  });
  expect(closed?.words_revision).toBeUndefined();
  expect(whileClosed).toEqual([]);
  expect(await refusal(answer)).toEqual({ code: "ISSUE_CLOSED", status: 409 });
  expect(reopened.resolution).toBeUndefined();
  expect(await openAsks()).toEqual([IDS.open]);
  expect((await node(running, IDS.answered)) as Node & { resolution?: unknown }).not.toHaveProperty(
    "resolution"
  );
  heldTheContract(running, 6);
});

test("a resolved question refuses an answer with ASK_RESOLVED", async () => {
  const running = launch();
  const path = `/api/v1/asks/${IDS.open}`;
  const resolved = await send(running, "POST", `${path}/resolve`, {
    kind: "resolved",
    reason: "The retention policy already sets this.",
  });
  expect(resolved.status).toBe(200);

  const answer = await send(running, "POST", `${path}/answer`, { selected: ["A day"] });
  expect(await refusal(answer)).toEqual({ code: "ASK_RESOLVED", status: 409 });
  expect(await node(running, IDS.open)).toMatchObject({
    resolution: { kind: "resolved", reason: "The retention policy already sets this." },
  });
  heldTheContract(running, 3);
});

test("each write the fake takes is one event of the issue, and a read or a refused write is none", async () => {
  const running = launch();
  const seq = () => issueState(running.world, KEY)?.lastSeq;
  const before = seq();

  await nodes(running);
  const afterRead = seq();
  await send(running, "POST", `/api/v2/issues/${KEY}/comments`, {
    body: "One.",
    under: `dispatch://${KEY}`,
  });
  await ops(running, { node: requirement(IDS.proposed), op: "settle" });
  await ops(running, { node: requirement(IDS.proposed), op: "settle" });

  expect(afterRead).toBe(before);
  expect(seq()).toBe((before ?? 0) + 2);
});

test("repeating a node's current words keeps its revision and appends no issue event", async () => {
  const running = launch();
  const issueSequence = async () => {
    const response = await read(running, `/api/v1/issues/${KEY}?referenced_by_count=none`);
    expect(response.status).toBe(200);
    const { last_seq } = (await response.json()) as { last_seq: number };
    expect(last_seq).toEqual(expect.any(Number));
    return last_seq;
  };
  const before = await issueSequence();
  const edit = {
    node: requirement(IDS.settled),
    op: "text",
    text: "Each log line names the source and destination.",
  };
  const changed = await ops(running, edit);
  expect(changed.status).toBe(200);
  const written = (await changed.json()) as {
    nodes: { address: string; revision: string; state: string }[];
  };
  expect(written.nodes).toEqual([
    { address: edit.node, revision: expect.any(String), state: "settled" },
  ]);
  expect(await issueSequence()).toBe(before + 1);

  const repeated = await ops(running, { ...edit, revision: written.nodes[0]?.revision });
  expect(repeated.status).toBe(200);
  expect(await repeated.json()).toEqual(written);
  expect(await issueSequence()).toBe(before + 1);
  heldTheContract(running, 5);
});

test("each world starts from the seed, also where two worlds share the endpoints", async () => {
  const first = launch();
  await ops(first, { node: requirement(IDS.proposed), op: "settle" });
  const shared = conversationScenario();
  const one = { fake: serve(shared.endpoints, shared.world), world: shared.world };
  await ops(one, { node: requirement(IDS.proposed), op: "settle" });

  const second = launch();
  const other = conversationScenario().world;
  const two = { fake: serve(shared.endpoints, other), world: other };

  expect((await node(first, IDS.proposed))?.state).toBe("settled");
  expect((await node(one, IDS.proposed))?.state).toBe("settled");
  expect((await node(second, IDS.proposed))?.state).toBe("proposed");
  expect((await node(two, IDS.proposed))?.state).toBe("proposed");
});

async function nodeRead(running: Running, to: string, trees = false) {
  const response = await fetch(
    `${running.fake.url}/api/v1/references?to=${encodeURIComponent(to)}&view=node`,
    { headers: trees ? { "dispatch-trees": "1" } : {} }
  );
  return { body: await response.json(), status: response.status };
}

test("a node read of a post, a reply and a question answers the row as Dispatch's node, with no edges", async () => {
  const running = launch();
  const seeded = await nodes(running);
  const madeAt = (id: string) => seeded.find((each) => each.id === id)?.made_at;
  const alice = { id: running.world.signedInAs.login, kind: "user", proven: true };
  const issue = { id: KEY, kind: "issue", question_document: null, ref: `dispatch://${KEY}` };
  const shape = (id: string, kind: string, text: string, parent: object, by: object) => ({
    body: {
      edges: [],
      node: {
        changed_at: madeAt(id),
        changed_by: [by],
        id,
        issue_key: KEY,
        kind,
        made_at: madeAt(id),
        made_by: [by],
        parent,
        parent_version: null,
        project: "CORE",
        question_document: null,
        ref: `dispatch://${KEY}/${kind}/${id}`,
        state: "live",
        text,
        visibility: "project",
      },
    },
    status: 200,
  });
  const texts = Object.fromEntries(seeded.map((each) => [each.id, each.text]));
  const agent = seeded.find((each) => each.id === IDS.agentReply)?.author[0];

  expect(await nodeRead(running, comment(IDS.personPost))).toEqual(
    shape(IDS.personPost, "comment", texts[IDS.personPost] ?? "", issue, alice)
  );
  expect(await nodeRead(running, comment(IDS.agentReply))).toEqual(
    shape(
      IDS.agentReply,
      "comment",
      texts[IDS.agentReply] ?? "",
      {
        id: IDS.personPost,
        kind: "comment",
        question_document: null,
        ref: comment(IDS.personPost),
      },
      agent ?? {}
    )
  );
  expect(await nodeRead(running, ask(IDS.open))).toMatchObject({
    body: { edges: [], node: { id: IDS.open, kind: "ask", parent: issue } },
    status: 200,
  });
  const treed = await nodeRead(running, comment(IDS.personPost), true);
  expect(treed.body.node.text_tree).toEqual({
    content: [
      { attrs: {}, content: [{ text: texts[IDS.personPost], type: "text" }], type: "paragraph" },
    ],
    type: "doc",
  });
  heldTheContract(running, 4);
});

test("a node-only read keeps an edited reply's provenance and canonical parent", async () => {
  const running = launch();
  const text = "Keep the newest **failed** run on top.";
  const edited = await send(running, "PATCH", `/api/v1/comments/${IDS.personReply}`, {
    body: text,
  });
  expect(edited.status).toBe(200);

  const ref = comment(IDS.personReply);
  const { body, status } = await nodeRead(running, ref, true);
  const alice = { id: "alice", kind: "user", proven: true };
  expect({ body, status }).toMatchObject({
    body: {
      edges: [],
      node: {
        changed_by: [alice],
        id: IDS.personReply,
        issue_key: KEY,
        kind: "comment",
        made_by: [alice],
        parent: { id: IDS.agentReply, kind: "comment", ref: comment(IDS.agentReply) },
        parent_version: null,
        project: "CORE",
        ref,
        state: "live",
        text,
        visibility: "project",
      },
    },
    status: 200,
  });
  const post = body.node;
  expect(Date.parse(post.changed_at)).toBeGreaterThan(Date.parse(post.made_at));
  expect(post.changed_at).toBe(post.edited_at);
  expect(runs(post.text_tree)).toEqual([
    ["Keep the newest ", []],
    ["failed", ["strong"]],
    [" run on top.", []],
  ]);
  heldTheContract(running, 2);
});

test("a node read names a row by a prefix of its id, and answers an unknown id as Dispatch does", async () => {
  const running = launch();
  const post = await send(running, "POST", `/api/v2/issues/${KEY}/comments`, {
    after: comment(IDS.personPost),
    body: "Keep the colours the terminal uses.",
    under: `dispatch://${KEY}`,
  });
  const { id } = (await post.json()) as { id: string };
  const unknown = "019a2c02-0000-7000-8000-0000000000ff";

  expect(await nodeRead(running, comment(id.slice(0, 8)))).toMatchObject({
    body: { edges: [], node: { id, kind: "comment", text: "Keep the colours the terminal uses." } },
    status: 200,
  });
  expect(await nodeRead(running, comment(unknown))).toEqual({
    body: { code: "NOT_FOUND", error: `no comment at ${unknown}` },
    status: 404,
  });
  const compact = IDS.personPost.replaceAll("-", "");
  expect(await nodeRead(running, comment(compact))).toEqual({
    body: { code: "NOT_FOUND", error: `no comment at ${compact}` },
    status: 404,
  });
  expect(running.fake.unanswered).toEqual([]);
  expect((await nodeRead(running, comment("019a2c02-0000-7000-8000-00000000000"))).status).toBe(
    501
  );
  expect(running.fake.unanswered).toEqual([
    `GET /api/v1/references?to=${encodeURIComponent(comment("019a2c02-0000-7000-8000-00000000000"))}&view=node: 019a2c02-0000-7000-8000-00000000000 names more than one row`,
  ]);
});

test("a node read of the spec and a part_of read pass to the shared endpoint", async () => {
  const running = launch();
  const spec = `dispatch://${KEY}/spec`;

  expect(await nodeRead(running, spec)).toMatchObject({
    body: { edges: [], node: { id: CONVERSATION_SPEC, kind: "artifact", ref: spec } },
    status: 200,
  });
  const partOf = await read(
    running,
    `/api/v1/references?to=${encodeURIComponent(spec)}&kind=part_of`
  );
  expect(partOf.status).toBe(200);
  expect(((await partOf.json()) as { edges: unknown[] }).edges).toHaveLength(2);
  heldTheContract(running, 2);
});

import { randomUUID } from "node:crypto";
import type { BrowserContext } from "@playwright/test";
import {
  createAgentMessage,
  createArtifactComment,
  createComment,
  createIssueArtifact,
  createMessage,
  getAsk,
  getComment,
  getInbox,
  getMessage,
  listAgentMessages,
  listMyReplies,
  putAgentState,
} from "./api";
import type { DispatchProcess } from "./harness-processes";
import {
  PRESS_KINDS,
  type PressKind,
  type PressSeed,
  seedInboxOpenPress,
} from "./inbox-open-press-seed";
import { decisionBlock } from "./inbox-reading-pane";
import { agentRowId, asSession, replyRowId, THREAD_SESSION } from "./inbox-threads";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect } from "./test";

export interface ParityThread {
  kind: PressKind;
  row: string;
  id: string;
  issue: string | null;
  artifact: string | null;
  storage: "comment" | "message" | "ask";
  members: string[];
  selected: string;
  subtree: string[];
  legacyRow?: string;
  blocks: string[];
}
export interface ParitySeed {
  press: PressSeed;
  threads: Record<SeedKind, ParityThread>;
  aliases: Record<string, string>;
}

const PARITY_TIME = "2026-01-01T00:00:00Z";
const ASK_KINDS: Partial<Record<PressKind, true>> = {
  "answered-ask": true,
  "open-ask": true,
  approval: true,
  decision: true,
  "decision-reply": true,
  "retired-decision": true,
};
export const PARITY_KINDS = PRESS_KINDS.filter(
  (kind): kind is Exclude<PressKind, "decision-reply" | "retired-decision"> =>
    kind !== "decision-reply" && kind !== "retired-decision"
);
export type ParityKind = (typeof PARITY_KINDS)[number];
const SEED_KINDS = [...PARITY_KINDS, "decision-reply", "retired-decision"] as const;
type SeedKind = (typeof SEED_KINDS)[number];
function parityText(kind: PressKind, name: string): string {
  return `PARITY_${kind}_${name}.\n\n> Quoted ${name} words.\n\nThe ${name} passage stays in this thread.`;
}
function uuid(kind: number, node: number): string {
  return `38260000-${String(kind + 1).padStart(4, "0")}-4000-8000-${String(node).padStart(12, "0")}`;
}

/** Pushes the agent root out of the session list's newest-fifty window with fifty newer
 *  conversations, and pins the session so the rail keeps a registry reader mounted. */
export async function evictAgentRoot(): Promise<string[]> {
  await putAgentState(THREAD_SESSION.session_id, { pinned: true });
  const roots: string[] = [];
  for (let start = 0; start < 50; start += 10) {
    const added = await Promise.all(
      Array.from({ length: 10 }, (_, offset) =>
        createAgentMessage(THREAD_SESSION.session_id, {
          body: `Newer conversation ${start + offset + 1}.`,
          delivery: "aside",
        })
      )
    );
    roots.push(...added.map((read) => read.id));
  }
  return roots;
}

/** Where the session list's window holds `root`, as `process` (either process when absent)
 *  answers it: -1 where the window leaves the root out. */
export async function agentRootWindow(root: string, process?: DispatchProcess) {
  const conversations = await listAgentMessages(
    THREAD_SESSION.session_id,
    process === undefined ? {} : { process }
  );
  const position = conversations.findIndex((read) => read.message.id === root);
  return {
    count: conversations.length,
    position,
    unread: position < 0 ? null : conversations[position]?.unread === true,
  };
}

export async function seedThreadParity(
  context: BrowserContext,
  baseURL: string
): Promise<ParitySeed> {
  const press = await seedInboxOpenPress(context, baseURL, "small");
  const aliases: Record<string, string> = { [press.documentId]: "owner/document" };
  const threads = {} as Record<SeedKind, ParityThread>;
  for (const [index, kind] of SEED_KINDS.entries()) {
    const row = press.rows[kind][0].row;
    const id = row.replace(/^(reply|agent):/, "");
    const storage =
      ASK_KINDS[kind] === true
        ? "ask"
        : kind === "agent" || kind === "issue-message"
          ? "message"
          : "comment";
    const artifact =
      kind === "document-comment" || kind === "unanchored-document-comment"
        ? press.documentId
        : null;
    const issue = artifact === null && kind !== "agent" ? press.issue : null;
    aliases[id] = `${kind}/root`;
    const table = storage === "message" ? "messages" : "comments";
    const parentColumn = storage === "message" ? "in_reply_to" : "reply_to";
    const prior = JSON.parse(
      await sql(
        storage === "ask"
          ? `select coalesce(jsonb_agg(id order by created_at, id), '[]') from comments where ask_id = ${sqlLiteral(id)}::uuid`
          : `with recursive prior as (
              select id, created_at from ${table} where ${parentColumn} = ${sqlLiteral(id)}::uuid
              union all
              select child.id, child.created_at from ${table} child join prior on child.${parentColumn} = prior.id
            ) select coalesce(jsonb_agg(id order by created_at, id), '[]') from prior`
      )
    ) as string[];
    // The server makes these turns' ids at random in each run, and both builds order equal times
    // by id, so one shared time would draw them in a different order in each run. A millisecond
    // apart keeps the order they were written in; the named equal pair below keeps fixed ids.
    for (const [position, old] of prior.entries()) {
      aliases[old] = `${kind}/seed-${position}`;
      await sql(
        `update ${table} set created_at = '2026-01-01T00:00:30Z'::timestamptz + ${position} * interval '1 millisecond' where id = ${sqlLiteral(old)}::uuid`
      );
    }
    if (storage === "ask") {
      await sql(
        `update asks set created_at = ${sqlLiteral(PARITY_TIME)}::timestamptz, answer = case when answer is null then null else jsonb_set(answer, '{at}', '"2026-01-01T00:00:10Z"') end where id = ${sqlLiteral(id)}::uuid`
      );
    } else {
      await sql(
        `update ${table} set body = ${sqlLiteral(parityText(kind, "root"))}, created_at = ${sqlLiteral(PARITY_TIME)}::timestamptz where id = ${sqlLiteral(id)}::uuid`
      );
    }
    const names = [
      "selected",
      "descendant",
      "descendant-leaf",
      "answer",
      "other",
      "deleted-middle",
      "under-deleted",
      "equal-first",
      "equal-second",
    ];
    const ids = names.map((_, node) => uuid(index, node + 1));
    for (const [node, name] of names.entries()) aliases[ids[node]] = `${kind}/${name}`;
    const selected = ids[0];
    const subtree = [selected, ids[1], ids[2], ids[3]];
    for (const [node, name] of names.entries()) {
      const own = ids[node];
      const parent =
        name === "descendant"
          ? selected
          : name === "descendant-leaf"
            ? ids[1]
            : name === "under-deleted"
              ? ids[5]
              : id;
      const time = `2026-01-01T00:${String(node >= 7 ? 9 : node + 1).padStart(2, "0")}:00Z`;
      const body = sqlLiteral(parityText(kind, name));
      const author = `jsonb_build_object('kind','session','id',${sqlLiteral(THREAD_SESSION.session_id)})`;
      if (storage === "message") {
        await sql(`insert into messages (id, issue_key, author, body, in_reply_to, target, created_at)
          values (${sqlLiteral(own)}::uuid, ${issue === null ? "null" : sqlLiteral(issue)}, ${author}, ${body}, ${sqlLiteral(parent)}::uuid,
            ${kind === "agent" ? sqlLiteral(`session:${THREAD_SESSION.session_id}`) : "null"}, ${sqlLiteral(time)}::timestamptz)`);
      } else {
        const reply = storage === "ask" && parent === id ? "null" : `${sqlLiteral(parent)}::uuid`;
        const answers = name === "answer" ? `${sqlLiteral(selected)}::uuid` : "null";
        await sql(`insert into comments (id, issue_key, artifact_id, author, body, reply_to, answers, ask_id, created_at)
          values (${sqlLiteral(own)}::uuid, ${issue === null ? "null" : sqlLiteral(issue)}, ${artifact === null ? "null" : `${sqlLiteral(artifact)}::uuid`},
            ${author}, ${body}, ${reply}, ${answers}, ${storage === "ask" ? `${sqlLiteral(id)}::uuid` : "null"}, ${sqlLiteral(time)}::timestamptz)`);
      }
    }
    await sql(
      `update ${table} set edited_at = '2026-01-01T01:00:00Z' where id = ${sqlLiteral(selected)}::uuid`,
      `update ${table} set deleted_at = '2026-01-01T01:01:00Z', deleted_by = author, body = '' where id = ${sqlLiteral(ids[5])}::uuid`
    );
    let block: { id: string };
    if (storage === "message") {
      if (kind === "agent") {
        block = await createAgentMessage(THREAD_SESSION.session_id, {
          body: parityText(kind, "block"),
          delivery: "aside",
          in_reply_to: id,
          in_reply_to_block: "b1",
        });
      } else {
        block = await createMessage(
          press.issue,
          { body: parityText(kind, "block"), in_reply_to: id, in_reply_to_block: "b1" },
          asSession()
        );
      }
    } else {
      const input =
        storage === "ask"
          ? { ask_id: id, body: parityText(kind, "block"), reply_to_block: "b1" }
          : { reply_to: id, body: parityText(kind, "block"), reply_to_block: "b1" };
      block =
        artifact === null
          ? await createComment(press.issue, input, asSession())
          : await createArtifactComment(artifact, input, asSession());
    }
    aliases[block.id] = `${kind}/block`;
    await sql(
      `update ${table} set created_at = '2026-01-01T00:10:00Z' where id = ${sqlLiteral(block.id)}::uuid`
    );
    await sql(
      `update user_threads set read_through = '2026-01-01T00:06:00Z', replied_at = '2026-01-01T00:10:00Z', last_reply_id = ${sqlLiteral(block.id)}::uuid where thread_id = ${sqlLiteral(id)}::uuid and login = 'alice'`
    );
    if (kind === "agent") {
      await sql(
        `delete from user_agent_read where login = 'alice' and session_id = ${sqlLiteral(THREAD_SESSION.session_id)}`,
        `delete from user_agent_state where login = 'alice' and session_id = ${sqlLiteral(THREAD_SESSION.session_id)}`,
        `delete from user_agent_reply_read where login = 'alice' and session_id = ${sqlLiteral(THREAD_SESSION.session_id)}`
      );
      await sql(`insert into user_agent_reply_read (login, session_id, reply_id)
        select 'alice', ${sqlLiteral(THREAD_SESSION.session_id)}, id from messages where id in (${ids.slice(0, 6).map(sqlLiteral).join(",")}) on conflict do nothing`);
      await sql(`insert into user_agent_reply_read (login, session_id, reply_id)
        select 'alice', ${sqlLiteral(THREAD_SESSION.session_id)}, id from messages where id in (${prior.map(sqlLiteral).join(",")}) on conflict do nothing`);
    }
    let legacyRow: string | undefined;
    if (storage === "comment") {
      // The current writer climbs to the head; only SQL can retain a legacy Inbox row naming a reply.
      await sql(`insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id, read_through, replied_at, last_reply_id)
        values ('alice', ${sqlLiteral(selected)}::uuid, 'comment', 'PRESS', ${issue === null ? "null" : sqlLiteral(issue)},
          ${artifact === null ? "null" : `${sqlLiteral(artifact)}::uuid`}, '2026-01-01T00:00:00Z', '2026-01-01T00:04:00Z', ${sqlLiteral(ids[3])}::uuid)
        on conflict (login, thread_id) do update set replied_at = excluded.replied_at, last_reply_id = excluded.last_reply_id`);
      legacyRow = replyRowId(selected);
    }
    threads[kind] = {
      kind,
      row,
      id,
      issue,
      artifact,
      storage,
      members: ids,
      selected,
      subtree,
      legacyRow,
      blocks: [block.id],
    };
  }
  await expect
    .poll(async () => {
      const listed = (await listMyReplies({ state: "inbox", kind: ["reply", "agent"] })).rows ?? [];
      return Object.values(threads)
        .filter((thread) => thread.legacyRow !== undefined)
        .every((thread) => listed.some((row) => row.thread_id === thread.selected));
    })
    .toBe(true);
  return { aliases, press, threads };
}

export async function focusedThread(thread: ParityThread) {
  const login = "alice";
  if (thread.storage === "ask") return getAsk(thread.id, { login });
  if (thread.storage === "comment") return getComment(thread.id, { login });
  if (thread.kind === "agent") {
    const read = (await listAgentMessages(THREAD_SESSION.session_id, { login })).find(
      (read) => read.message.id === thread.id
    );
    if (read === undefined) throw new Error(`missing agent conversation ${thread.id}`);
    return read;
  }
  if (thread.issue === null) throw new Error("an issue message must have an issue owner");
  return getMessage(thread.issue, thread.id, { login });
}
export async function seedRetiredTimingControl(seed: ParitySeed): Promise<{
  thread: ParityThread;
  matched: unknown;
  selected: { artifact: string; block: string };
}> {
  const thread = seed.threads["retired-decision"];
  const { ask } = await getAsk(thread.id, { login: "alice", process: "b" });
  if (thread.issue === null || ask.block_id === null || ask.block_artifact === undefined)
    throw new Error("the retired timing fixture has no issue-owned decision block");
  expect(ask.state).toBe("open");
  expect(ask.answer).toBeNull();
  const blockId = `retired-live-control-${randomUUID()}`;
  await createIssueArtifact(
    thread.issue,
    {
      content: [
        "# Live timing control",
        "",
        ...decisionBlock(
          blockId,
          ask.question,
          (ask.options ?? []).map((option) => option.label)
        ),
      ].join("\n"),
      name: `${blockId}.md`,
    },
    { process: "b" }
  );
  let controlId: string | undefined;
  await expect
    .poll(async () => {
      controlId = (await getInbox({ login: "alice", process: "b" })).find(
        (row) => row.block_id === blockId
      )?.id;
      return controlId !== undefined;
    })
    .toBe(true);
  if (controlId === undefined) throw new Error("the real live control was not indexed");
  const copiedBlock = await createComment(
    thread.issue,
    { ask_id: controlId, body: parityText("retired-decision", "block"), reply_to_block: "b1" },
    { ...asSession(), process: "b" }
  );
  const rows = JSON.parse(
    await sql(`select coalesce(jsonb_agg(id order by created_at, id), '[]')
      from comments where ask_id = ${sqlLiteral(thread.id)}::uuid`)
  ) as string[];
  const prefix = randomUUID().slice(0, 24);
  const mapping = new Map(
    [...rows].sort().map((id, index) => [id, `${prefix}${String(index + 1).padStart(12, "0")}`])
  );
  mapping.set(thread.blocks[0], copiedBlock.id);
  const mapped = (id: string) => {
    const copy = mapping.get(id);
    if (copy === undefined) throw new Error(`the live control has no corresponding reply ${id}`);
    return copy;
  };
  const mappedColumn = (name: string) =>
    `case ${name} ${rows.map((id) => `when ${sqlLiteral(id)}::uuid then ${sqlLiteral(mapped(id))}::uuid`).join(" ")} else ${name} end`;
  for (const id of rows) {
    if (id === thread.blocks[0]) {
      await sql(`update comments set created_at = source.created_at
        from comments source where comments.id = ${sqlLiteral(copiedBlock.id)}::uuid
        and source.id = ${sqlLiteral(id)}::uuid`);
      continue;
    }
    await sql(`insert into comments
      (id, issue_key, artifact_id, author, body, reply_to, answers, ask_id, created_at, edited_at, deleted_at, deleted_by)
      select ${sqlLiteral(mapped(id))}::uuid, issue_key, artifact_id, author, body,
        ${mappedColumn("reply_to")}, ${mappedColumn("answers")}, ${sqlLiteral(controlId)}::uuid,
        created_at, edited_at, deleted_at, deleted_by
      from comments where id = ${sqlLiteral(id)}::uuid`);
  }
  await sql(`insert into user_threads
    (login, thread_id, kind, project_key, issue_key, artifact_id, read_through, replied_at, last_reply_id)
    select login, ${sqlLiteral(controlId)}::uuid, kind, project_key, issue_key, artifact_id,
      read_through, replied_at, ${mappedColumn("last_reply_id")}
    from user_threads where thread_id = ${sqlLiteral(thread.id)}::uuid
    on conflict (login, thread_id) do update set read_through = excluded.read_through,
      replied_at = excluded.replied_at, last_reply_id = excluded.last_reply_id`);
  seed.aliases[controlId] = seed.aliases[thread.id];
  for (const [id, copy] of mapping) seed.aliases[copy] = seed.aliases[id] ?? id;
  await sql(`update asks set created_at = source.created_at
    from asks source where asks.id = ${sqlLiteral(controlId)}::uuid and source.id = ${sqlLiteral(thread.id)}::uuid`);
  const [selectedRead, controlRead] = await Promise.all([
    getAsk(thread.id, { login: "alice", process: "b", headers: { "Dispatch-Trees": "1" } }),
    getAsk(controlId, { login: "alice", process: "b", headers: { "Dispatch-Trees": "1" } }),
  ]);
  const core = (read: typeof selectedRead) => {
    if (read.replies === null || read.replies.length === 0)
      throw new Error("the retired timing control needs two nonempty conversations");
    return {
      question: read.ask.question,
      options: read.ask.options?.map(({ label, description }) => ({ label, description })),
      multiple: read.ask.multiple,
      urgency: read.ask.urgency,
      state: read.ask.state,
      answer: read.ask.answer,
      author: read.ask.author,
      waitingOn: read.ask.waiting_on,
      waitingOnPerson: read.ask.waiting_on_person,
      replies: read.replies.map((reply) => ({
        id: seed.aliases[reply.id] ?? reply.id,
        body: reply.body,
        author: reply.author,
        ask: seed.aliases[reply.ask_id ?? ""] ?? reply.ask_id,
        parent: seed.aliases[reply.reply_to ?? ""] ?? reply.reply_to,
        answers: seed.aliases[reply.answers ?? ""] ?? reply.answers,
        createdAt: reply.created_at,
        editedAt: reply.edited_at,
        deletedAt: reply.deleted_at,
        deletedBy: reply.deleted_by,
      })),
    };
  };
  expect(core(controlRead)).toEqual(core(selectedRead));
  const marks = JSON.parse(
    await sql(`select jsonb_agg(jsonb_build_object('root', id, 'readThrough',
    (select read_through from user_threads where thread_id = id and login = 'alice')) order by id)
    from unnest(array[${sqlLiteral(thread.id)}::uuid, ${sqlLiteral(controlId)}::uuid]) id`)
  ) as { root: string; readThrough: string | null }[];
  expect(marks[0].readThrough).toBe(marks[1].readThrough);
  const decoyId = seed.press.decoy.row.replace(/^reply:/, "");
  const decoy = await getComment(decoyId, { process: "b" });
  if (decoy.comment.issue_key === null) throw new Error("the decoy has no issue owner");
  await createComment(
    decoy.comment.issue_key,
    { body: "The timing control is ready.", reply_to: decoyId },
    { ...asSession(), process: "b" }
  );
  return {
    thread: {
      ...thread,
      id: controlId,
      row: controlId,
      members: thread.members.map(mapped),
      selected: mapped(thread.selected),
      subtree: thread.subtree.map(mapped),
      blocks: thread.blocks.map(mapped),
    },
    matched: { reader: "alice", selected: selectedRead, control: controlRead, marks },
    selected: { artifact: ask.block_artifact.id, block: ask.block_id },
  };
}

export async function seedConversationControl(
  thread: ParityThread,
  aliases: Record<string, string>
): Promise<ParityThread> {
  const rows = JSON.parse(
    await sql(`with recursive conversation as (
      select id, in_reply_to, created_at, 0 as depth from messages where id = ${sqlLiteral(thread.id)}::uuid
      union all
      select child.id, child.in_reply_to, child.created_at, parent.depth + 1
      from messages child join conversation parent on child.in_reply_to = parent.id
    ) select jsonb_agg(jsonb_build_object('id', id, 'parent', in_reply_to) order by depth, created_at, id)
      from conversation`)
  ) as { id: string; parent: string | null }[];
  const body = await sql(`select body from messages where id = ${sqlLiteral(thread.id)}::uuid`);
  const root = await createAgentMessage(
    THREAD_SESSION.session_id,
    { body, delivery: "aside" },
    { process: "a" }
  );
  const mapping = new Map<string, string>([[thread.id, root.id]]);
  const prefix = randomUUID().slice(0, 24);
  // Equal-time replies use id order, which the control must preserve too.
  for (const [index, row] of rows
    .filter((row) => row.id !== thread.id)
    .sort((left, right) => left.id.localeCompare(right.id))
    .entries())
    mapping.set(row.id, `${prefix}${String(index + 1).padStart(12, "0")}`);
  const mapped = (id: string) => {
    const value = mapping.get(id);
    if (value === undefined) throw new Error(`the control has no corresponding message for ${id}`);
    return value;
  };
  for (const row of rows) {
    if (row.id === thread.id) continue;
    if (row.parent === null) throw new Error("a control reply has no parent");
    await sql(`insert into messages
      (id, issue_key, author, body, in_reply_to, target, created_at, edited_at, deleted_at, deleted_by)
      select ${sqlLiteral(mapped(row.id))}::uuid, issue_key, author, body,
        ${sqlLiteral(mapped(row.parent))}::uuid, target, created_at, edited_at, deleted_at, deleted_by
      from messages where id = ${sqlLiteral(row.id)}::uuid`);
    await sql(`insert into user_agent_reply_read (login, session_id, reply_id)
      select login, session_id, ${sqlLiteral(mapped(row.id))}::uuid
      from user_agent_reply_read where reply_id = ${sqlLiteral(row.id)}::uuid on conflict do nothing`);
  }
  for (const [old, copy] of mapping)
    aliases[copy] = (aliases[old] ?? old).replace(/^agent\//, "control/");
  await sql(
    `update messages set created_at = (select created_at from messages where id = ${sqlLiteral(thread.id)}::uuid) where id = ${sqlLiteral(root.id)}::uuid`,
    `update messages set created_at = now() where id = ${sqlLiteral(mapped(thread.blocks[0]))}::uuid`
  );
  return {
    ...thread,
    id: root.id,
    row: agentRowId(root.id),
    members: thread.members.map(mapped),
    selected: mapped(thread.selected),
    subtree: thread.subtree.map(mapped),
    blocks: thread.blocks.map(mapped),
  };
}

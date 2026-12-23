import { randomUUID } from "node:crypto";
import { DISPATCH_EVENT_BODY_MAX } from "@legion/contracts/dispatch-tools";
import type { BrowserContext, Page } from "@playwright/test";
import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import {
  answerAsk,
  createAgentMessage,
  createArtifactComment,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  editArtifact,
  getAsk,
  getComment,
  getInbox,
  getMessage,
  listAgentMessages,
  listMyReplies,
  patchIssue,
  putAgentState,
} from "./api";
import {
  connectedDot,
  documentEditor,
  documentTransport,
  placeCaret,
  selectTextIn,
} from "./editor";
import type { DispatchProcess } from "./harness-processes";
import { PARITY_KINDS, type PressKind, type PressSeed } from "./inbox-open-press-record";
import { seedInboxOpenPress } from "./inbox-open-press-seed";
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
  /** A decision's block in its document, which both builds draw the decision in. */
  block?: string;
}
/** The stable names a recording gives the ids a seed made, which differ in each run. */
export interface ParityAliases {
  aliases: Record<string, string>;
}
export interface ParitySeed extends ParityAliases {
  press: PressSeed;
  threads: Record<SeedKind, ParityThread>;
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
export const SEED_KINDS = [...PARITY_KINDS, "retired-decision"] as const;
export type SeedKind = (typeof SEED_KINDS)[number];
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
    // The kind's other press row is an ask of the same document, whose id the server makes at
    // random in each run, so its name is aliased wherever a capture reads it.
    if (storage === "ask") {
      const other = press.rows[kind][1].row.replace(/^(reply|agent):/, "");
      if (other !== id) aliases[other] ??= `${kind}/second`;
    }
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
      // Every read of an answer takes its time from the ask's node (`NodeAnswer.ApplyTo` in
      // `asks/settle.go`), which Settle writes with the row's, so the node takes the row's time
      // too: left at the seeding's own, the answer reads newer than every reply below.
      await sql(
        `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
          select t.from_kind, t.from_id, t.kind, t.to_kind, a.answer->>'at', now(), t.who, 0, null, true
          from graph_tuples t join asks a on a.id::text = t.from_id
          where t.from_kind = 'ask' and t.from_id = ${sqlLiteral(id)} and t.kind = 'answered_at' and t.to_kind = 'value' and t.asserted
          order by t.seq desc limit 1`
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
    // An open decision's asker reads its thread as any participant does: her row is written here
    // whether or not her write of the document made one, so its session replies stand unread.
    await sql(
      kind === "decision"
        ? `insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id, read_through, replied_at, last_reply_id)
          values ('alice', ${sqlLiteral(id)}::uuid, 'ask', 'PRESS', ${sqlLiteral(press.issue)}, null,
            '2026-01-01T00:06:00Z', '2026-01-01T00:10:00Z', ${sqlLiteral(block.id)}::uuid)
          on conflict (login, thread_id) do update set read_through = excluded.read_through,
            replied_at = excluded.replied_at, last_reply_id = excluded.last_reply_id`
        : `update user_threads set read_through = '2026-01-01T00:06:00Z', replied_at = '2026-01-01T00:10:00Z', last_reply_id = ${sqlLiteral(block.id)}::uuid where thread_id = ${sqlLiteral(id)}::uuid and login = 'alice'`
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
      await insertLegacyRow("alice", { issue, artifact }, selected, {
        repliedAt: "2026-01-01T00:04:00Z",
        lastReply: ids[3],
      });
      legacyRow = replyRowId(selected);
    }
    const blockOf =
      kind === "decision" || kind === "decision-reply" || kind === "retired-decision"
        ? (await getAsk(id)).ask.block_id
        : null;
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
      ...(blockOf === null ? {} : { block: blockOf }),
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

/** Lists `reply` for `login` as a legacy Inbox row, `reply:<reply>`, whose newest reply by
 *  another is `lastReply` at `repliedAt`: the current writer climbs to the head, so only SQL can
 *  keep a row that names a reply. */
export async function insertLegacyRow(
  login: string,
  owner: Pick<ParityThread, "issue" | "artifact">,
  reply: string,
  { repliedAt, lastReply }: { repliedAt: string; lastReply: string }
): Promise<void> {
  await sql(`insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id, read_through, replied_at, last_reply_id)
    values (${sqlLiteral(login)}, ${sqlLiteral(reply)}::uuid, 'comment', 'PRESS', ${owner.issue === null ? "null" : sqlLiteral(owner.issue)},
      ${owner.artifact === null ? "null" : `${sqlLiteral(owner.artifact)}::uuid`}, '2026-01-01T00:00:00Z', ${sqlLiteral(repliedAt)}, ${sqlLiteral(lastReply)}::uuid)
    on conflict (login, thread_id) do update set replied_at = excluded.replied_at, last_reply_id = excluded.last_reply_id`);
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
      block: blockId,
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

/** The states a decision row is pressed in for its stages: from its question row, open and with
 *  its block malformed four ways; from its Reply row, answered, with its issue closed, and with
 *  the page's schema raised past the document's (`raiseDecisionSchema`), so it reads read-only. */
export const DECISION_STATES = [
  "open",
  "answered",
  "closed",
  "schema-read-only",
  "second-list",
  "empty-question",
  "empty-option",
  "wording-bound",
] as const;
export type DecisionState = (typeof DECISION_STATES)[number];

const STATE_BLOCK = "state-decision";
const STATE_QUESTION = "Which service moves first?";
const STATE_OPTIONS = ["Ledger first", "Mirrors first"] as const;

function stateBlock(page: Page) {
  return documentEditor(page).locator(`[data-dispatch-ask-block="${STATE_BLOCK}"]`);
}

/** An issue whose spec holds one decision in `state`, the thread its row opens, and the spec's
 *  artifact id, which the decision's document read names. Alice also has a decoy thread on another
 *  issue, so a press can first take the selection off the decision's row. */
export async function seedDecisionState(
  context: BrowserContext,
  state: DecisionState
): Promise<{ seed: ParityAliases; thread: ParityThread; document: string }> {
  await createProject({ key: "DECIDE", name: "Decisions" });
  const crossed = state === "second-list";
  const issue = await createIssue({
    project: "DECIDE",
    spec: [
      "# Rollout",
      "",
      "## Rollout order",
      "",
      "The ledger and the mirrors move in turn.",
      "",
      ...(crossed
        ? [
            `:::ask{#${STATE_BLOCK} urgency="med" multiple="false" state="open"}`,
            STATE_QUESTION,
            "",
            CROSSED_OPTIONS[0],
            ":::",
            "",
          ]
        : decisionBlock(STATE_BLOCK, STATE_QUESTION, STATE_OPTIONS)),
    ].join("\n"),
    title: "Rollout order",
  });
  let askId: string | undefined;
  let artifactId: string | undefined;
  await expect
    .poll(async () => {
      const row = (await getInbox()).find((listed) => listed.block_id === STATE_BLOCK);
      askId = row?.id;
      artifactId = row?.block_artifact?.id;
      return askId !== undefined && artifactId !== undefined;
    })
    .toBe(true);
  if (askId === undefined || artifactId === undefined)
    throw new Error("the decision block opened no ask");
  const aliases: Record<string, string> = {
    [askId]: "decision/state/root",
    [artifactId]: "decision/state/document",
  };
  const answered = state === "answered" || state === "closed" || state === "schema-read-only";
  if (answered) {
    await answerAsk(askId, { expected_edited_at: null, selected: [STATE_OPTIONS[0]] });
    const reply = await createComment(
      issue.key,
      { ask_id: askId, body: "Ledger first, I think." },
      asSession()
    );
    aliases[reply.id] = "decision/state/reply";
    if (state === "closed") await patchIssue(issue.key, { status: "done" });
  } else if (state !== "open") {
    await malformDecision(context, issue.key, state);
    // Settlement marks a block it cannot read and leaves its ask as it was, still listed.
    await expect
      .poll(async () => (await getInbox()).some((listed) => listed.id === askId))
      .toBe(true);
  }
  await writeDecoy();
  return {
    document: artifactId,
    seed: { aliases },
    thread: {
      kind: answered ? "decision-reply" : "decision",
      row: answered ? replyRowId(askId) : askId,
      id: askId,
      issue: issue.key,
      artifact: null,
      storage: "ask",
      members: [],
      selected: askId,
      subtree: [],
      blocks: [],
      block: STATE_BLOCK,
    },
  };
}

/** A thread of alice's on another issue than the decisions', so a press can first take the
 *  selection off a decision's row, or the page open at it; answers its row. */
async function writeDecoy(): Promise<{ row: string; root: string }> {
  const decoy = await createIssue({ project: "DECIDE", title: "A small decoy" });
  const decoyRoot = await createComment(decoy.key, { body: "A decoy thread." });
  await createComment(decoy.key, { body: "A decoy reply.", reply_to: decoyRoot.id }, asSession());
  await expect
    .poll(async () =>
      ((await listMyReplies({ state: "inbox", kind: ["reply"] })).rows ?? []).some(
        (listed) => listed.thread_id === decoyRoot.id
      )
    )
    .toBe(true);
  return { row: replyRowId(decoyRoot.id), root: decoyRoot.id };
}

const PAIR_BLOCKS = ["pair-decision-first", "pair-decision-second"] as const;

/** An issue whose spec holds two open decisions, each a row of alice's, the threads those rows
 *  open in the spec's order, and the spec's artifact id, which both blocks' readiness reads name.
 *  Alice also has a decoy thread on another issue (`writeDecoy`), which the page can open at, so
 *  neither decision is drawn before its press. */
export async function seedDecisionPair(): Promise<{
  seed: ParityAliases;
  threads: readonly [ParityThread, ParityThread];
  document: string;
  decoy: { row: string; root: string };
}> {
  await createProject({ key: "DECIDE", name: "Decisions" });
  const issue = await createIssue({
    project: "DECIDE",
    spec: [
      "# Rollout",
      "",
      "## Rollout order",
      "",
      "The ledger and the mirrors move in turn.",
      "",
      ...decisionBlock(PAIR_BLOCKS[0], STATE_QUESTION, STATE_OPTIONS),
      "## Reads after the move",
      "",
      "Reads go to one store once both have moved.",
      "",
      ...decisionBlock(PAIR_BLOCKS[1], "Which store answers reads after the move?", [
        "The ledger",
        "The mirrors",
      ]),
    ].join("\n"),
    title: "Rollout order",
  });
  const listed = new Map<string, { ask: string; artifact: string }>();
  await expect
    .poll(async () => {
      for (const row of await getInbox()) {
        const artifact = row.block_artifact?.id;
        if (row.block_id !== null && artifact !== undefined)
          listed.set(row.block_id, { ask: row.id, artifact });
      }
      return PAIR_BLOCKS.every((block) => listed.has(block));
    })
    .toBe(true);
  const thread = (block: string): ParityThread => {
    const ask = listed.get(block)?.ask;
    if (ask === undefined) throw new Error(`the decision block ${block} opened no ask`);
    return {
      kind: "decision",
      row: ask,
      id: ask,
      issue: issue.key,
      artifact: null,
      storage: "ask",
      members: [],
      selected: ask,
      subtree: [],
      blocks: [],
      block,
    };
  };
  const first = thread(PAIR_BLOCKS[0]);
  const second = thread(PAIR_BLOCKS[1]);
  const document = listed.get(PAIR_BLOCKS[0])?.artifact;
  if (document === undefined) throw new Error("the decision blocks name no document");
  const decoy = await writeDecoy();
  return {
    decoy,
    document,
    seed: {
      aliases: {
        [first.id]: "decision/pair/first",
        [second.id]: "decision/pair/second",
        [document]: "decision/pair/document",
      },
    },
    threads: [first, second],
  };
}

/** Edits the decision in the live document, where no write route's check runs, so the block
 *  breaks a rule every write route refuses (`INVALID_ASK_BLOCK`), and waits until settlement has
 *  marked it with the server's own reason, which opens with the block's id. */
async function malformDecision(
  context: BrowserContext,
  issueKey: string,
  state: Exclude<DecisionState, "open" | "answered" | "closed" | "schema-read-only">
): Promise<void> {
  const errors: string[] = [];
  const pages =
    state === "second-list"
      ? await crossOptionLists(issueKey, context, CROSSED_OPTIONS, errors)
      : [await context.newPage()];
  try {
    const [page] = pages;
    if (state !== "second-list") {
      page.on("pageerror", (error) => errors.push(error.message));
      await page.goto(`/issues/${issueKey}`);
      await expect(connectedDot(page)).toHaveText("connected");
      const content = stateBlock(page).locator(":scope > [data-proof-block-content]");
      await expect(content).toContainText(STATE_QUESTION);
      if (state === "empty-question") {
        await selectTextIn(page, content.locator(":scope > p").first(), STATE_QUESTION);
        await page.keyboard.press("Backspace");
      } else if (state === "empty-option") {
        await selectTextIn(page, content.locator(":scope > ul li").first(), STATE_OPTIONS[0]);
        await page.keyboard.press("Backspace");
      } else {
        await placeCaret(page, "after", STATE_QUESTION, content);
        await page.keyboard.insertText(` ${"w".repeat(DISPATCH_EVENT_BODY_MAX)}`);
      }
    }
    await expect(stateBlock(page)).toHaveAttribute("data-dispatch-ask-malformed", "true");
    await expect(stateBlock(page).getByText(`ask block "${STATE_BLOCK}"`)).toBeVisible({
      timeout: 30_000,
    });
    expect(errors).toEqual([]);
  } finally {
    for (const page of pages) await page.close();
  }
}

/** The options of the crossed decision: the first is a paragraph its block holds under the
 *  question, and the second is written after it. */
const CROSSED_OPTIONS = ["Option A", "Option B"] as const;

/** Opens the decision in one page per option, all in `context`, and while neither edit reaches
 *  the server or the other page has the first make the paragraph holding its option a list and
 *  the second write its option as a list after that paragraph; then lets both through at once, so
 *  the merged block holds two lists, as `ask-concurrent-edit.e2e.ts` crosses them: no write route
 *  can make such a block. A list may stand only last in a block, so each page's list is its last
 *  block; and the two edits stand at two places, so the lists merge in one order every run, where
 *  inserts at one place would be ordered by each page's own random client id. */
async function crossOptionLists(
  issueKey: string,
  context: BrowserContext,
  options: readonly string[],
  errors: string[]
): Promise<Page[]> {
  const opened = [];
  for (const option of options) {
    const page = await context.newPage();
    page.on("pageerror", (error) => errors.push(error.message));
    await page.clock.install();
    const transport = await documentTransport(page);
    await page.goto(`/issues/${issueKey}`);
    opened.push({ option, page, transport });
  }
  for (const { page } of opened) {
    await expect(connectedDot(page)).toHaveText("connected");
    await expect(stateBlock(page)).toContainText(STATE_QUESTION);
  }
  for (const { transport } of opened) {
    transport.hold();
    await transport.sever();
  }
  await Promise.all(
    opened.map(async ({ option, page }, index) => {
      if (index === 0) {
        await placeCaret(page, "before", option, stateBlock(page));
      } else {
        // The option first, then the `- ` input rule before it: inserted into an empty item, the
        // text lands in the question, since the block hides an empty option while it reads as
        // malformed.
        await placeCaret(page, "after", CROSSED_OPTIONS[0], stateBlock(page));
        await page.keyboard.press("Enter");
        await page.keyboard.insertText(option);
        await page.keyboard.press("Home");
      }
      await page.keyboard.type("- ");
      await expect(stateBlock(page).getByRole("listitem")).toHaveText(option);
    })
  );
  await Promise.all(opened.map(({ transport }) => transport.release()));
  // The provider waits a reconnect delay drawn from [0, RECONNECT_SPREAD_MS), which the pages'
  // own clocks spend.
  await Promise.all(opened.map(({ page }) => page.clock.runFor(RECONNECT_SPREAD_MS)));
  return opened.map(({ page }) => page);
}

/** A block no document of the seed holds. */
export const MISSING_BLOCK = "parity-missing-block";

/** Points `thread`'s anchor at a block its document does not hold, with its anchor not orphaned,
 *  so its row names a block the drawn document lacks. */
export async function anchorToMissingBlock(thread: ParityThread): Promise<void> {
  await sql(
    `update comments set anchor = jsonb_set(anchor, '{block_id}', to_jsonb(${sqlLiteral(MISSING_BLOCK)}::text)) where id = ${sqlLiteral(thread.id)}::uuid`
  );
  await expect
    .poll(async () => {
      const row = ((await listMyReplies({ state: "inbox", kind: ["reply"] })).rows ?? []).find(
        (listed) => listed.thread_id === thread.id
      );
      return row?.kind === "comment"
        ? { block: row.anchor?.block_id, orphaned: row.anchor?.orphaned }
        : null;
    })
    .toEqual({ block: MISSING_BLOCK, orphaned: false });
}

/** Deletes the words `thread`'s anchor quotes from its document, which orphans the anchor. */
export async function orphanAnchor(thread: ParityThread): Promise<void> {
  const { anchor } = (await getComment(thread.id)).comment;
  if (anchor === null || anchor === undefined) throw new Error(`${thread.kind} has no anchor`);
  await editArtifact(
    anchor.artifact_id,
    { ops: [{ find: anchor.quote, op: "delete" }], summary: "The anchored words go" },
    asSession()
  );
  await expect
    .poll(async () => {
      const row = ((await listMyReplies({ state: "inbox", kind: ["reply"] })).rows ?? []).find(
        (listed) => listed.thread_id === thread.id
      );
      return row?.kind === "comment" ? row.anchor?.orphaned : undefined;
    })
    .toBe(true);
}

/** The document `thread` opens in: its decision block's, or its anchor's. */
export async function threadDocument(thread: ParityThread): Promise<string> {
  if (thread.storage === "ask") {
    const { ask } = await getAsk(thread.id);
    if (ask.block_artifact === undefined) throw new Error(`${thread.kind} has no block document`);
    return ask.block_artifact.id;
  }
  const { anchor } = (await getComment(thread.id)).comment;
  if (anchor === null || anchor === undefined) throw new Error(`${thread.kind} has no anchor`);
  return anchor.artifact_id;
}

/** Points the decision `thread` at a block its document does not hold, with its ask still open
 *  and listed, so its row names a block the drawn document lacks. */
export async function moveDecisionBlock(thread: ParityThread): Promise<void> {
  await sql(
    `update asks set block_id = ${sqlLiteral(MISSING_BLOCK)} where id = ${sqlLiteral(thread.id)}::uuid`
  );
  await expect.poll(async () => (await getAsk(thread.id)).ask.block_id).toBe(MISSING_BLOCK);
}

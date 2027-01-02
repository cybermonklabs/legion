import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  getIssue,
  handAskOn,
  listComments,
  listIssueAsks,
  uploadIssueFile,
} from "./api";
import { insertItems } from "./hand-written-rows";
import { asPlanner, pause } from "./issue-layout-seed-support";
import { planDocument, specDocument, verificationDocument } from "./issue-layout-seed-text";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";

const PROJECT = "SCALE";

const SCALE_READER = "bob";

const FLOORS = {
  children: 25,
  replies: 60,
  threads: 25,
  waiting: 6,
} as const;

const ROLE_DOCUMENTS = 3;

const REQUIREMENTS = 8;

const SMALL_DOCUMENT_BLOCKS = 3;

const FIGURE_BYTES = new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64"));

const DRAIN_POLL_MS = 2_000;

const DRAIN_BOUND_MS = 300_000;

const CURSOR_BOUND_MS = 60_000;

const COPY = {
  asks: FLOORS.waiting,
  census: "INFRA-3149",
  comments: 113,
  documents: 66,
  files: 39,
  label: "the issue with the most parts",
} as const;

export interface ScaleCopy {
  readonly census: string;
  readonly key: string;
}

export interface WrittenComment {
  readonly id: string;
  readonly seq: number;
}

export async function tenAtATime<T>(
  count: number,
  send: (index: number) => Promise<T>
): Promise<T[]> {
  const answered: T[] = [];
  for (let start = 0; start < count; start += 10) {
    answered.push(
      ...(await Promise.all(
        Array.from({ length: Math.min(10, count - start) }, (_value, offset) =>
          send(start + offset)
        )
      ))
    );
  }
  return answered;
}

function generatedDocument(number: number, blocks: number): string {
  const paragraphs = Array.from(
    { length: blocks },
    (_value, index) => `Paragraph ${index + 1} of record ${number} of the copy.`
  );
  return `${paragraphs.join("\n\n")}\n`;
}

export async function writeCommentsWithEvents(
  key: string,
  count: number,
  inserts: string
): Promise<WrittenComment[]> {
  const issue = sqlLiteral(key);
  const payload = `jsonb_build_object(
      'id', w.id::text, 'issue_key', ${issue}, 'artifact_id', null, 'author', w.author,
      'body', w.body, 'anchor', null, 'reply_to', w.reply_to::text, 'answers', w.answers::text,
      'ask_id', w.ask_id::text, 'turn', w.turn, 'resolved', false, 'resolved_by', null,
      'resolved_at', null, 'edited_at', null, 'deleted_at', null, 'deleted_by', null,
      'suggestion', null,
      'created_at', to_char(w.created_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
      'mentions', '[]'::jsonb, 'deliveries', '[]'::jsonb, 'reply_block', null,
      'artifact_name', '', 'suppress_route', false
    ) || case when w.reply_to is null then '{}'::jsonb
              else jsonb_build_object('thread_root_id', w.reply_to::text) end`;
  const out = await insertItems(
    "begin",
    "select pg_current_xact_id()",
    `select setval('events_id_seq', greatest(nextval('events_id_seq'),
       (select coalesce(max(event_id), 0) + 1 from block_index_event_cursors)))`,
    `with ${inserts},
     bumped as (
       update issues set last_seq = last_seq + ${count} where key = ${issue}
       returning last_seq - ${count} as before
     ),
     logged as (
       insert into events (issue_key, seq, type, actor, payload, notify)
       select ${issue}, ordered.seq, 'comment.created', ordered.author, ordered.payload, false
       from (
         select bumped.before + row_number() over (order by w.created_at, w.id) as seq,
                w.author, ${payload} as payload
         from written w cross join bumped
         order by 1
       ) ordered
       returning id, seq, payload->>'id' as comment_id
     ),
     delivered as (
       insert into event_delivery_state (id, published_at) select id, now() from logged
     )
     select seq || '|' || comment_id from logged order by seq`,
    "commit"
  );
  return out.split("\n").flatMap((line) => {
    const written = /^(\d+)\|([0-9a-f-]{36})$/u.exec(line.trim());
    return written === null ? [] : [{ id: written[2] ?? "", seq: Number(written[1]) }];
  });
}

async function writeCommentsThroughApi(key: string, messages: readonly string[]): Promise<void> {
  const where = `the copy of ${COPY.census} (${key})`;
  const root = (index: number) => ({ body: `Comment ${index + 1} on the copy of ${COPY.label}.` });
  const first = await createComment(key, root(0));
  const roots = await tenAtATime(COPY.comments - FLOORS.replies - 1, (index) =>
    createComment(key, root(index + 1))
  );
  const replies = await tenAtATime(FLOORS.replies, (index) =>
    createComment(
      key,
      {
        body: `Reply ${index + 1} to the first comment on the copy of ${COPY.label}.`,
        reply_to: first.id,
      },
      asPlanner
    )
  );
  const written = [...messages, ...[first, ...roots, ...replies].map((comment) => comment.id)];
  const listed = await listComments(key);
  const ids = new Set(listed.map((comment) => comment.id));
  const missing = written.filter((id) => !ids.has(id)).length;
  const repliesListed = listed.filter((comment) => comment.reply_to === first.id).length;
  if (listed.length !== written.length || missing > 0 || repliesListed !== FLOORS.replies) {
    throw new Error(
      `${where}: GET /api/v1/issues/${key}/comments lists ${listed.length} comments, ${missing} of the ${written.length} written missing, and ${repliesListed} replies on the first, where ${FLOORS.replies} were written`
    );
  }
}

async function writeCopy(): Promise<string> {
  const copyOf = `the copy of ${COPY.label}`;
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    spec: specDocument({ openQuestion: false, requirements: REQUIREMENTS, summary: true }),
    title: `A copy of the size of ${COPY.label}`,
  });
  const key = issue.key;
  await Promise.all([
    createIssueArtifact(key, {
      content: verificationDocument({
        checks: REQUIREMENTS,
        issueKey: key,
        requirements: REQUIREMENTS,
      }),
      name: "verification.md",
    }),
    createIssueArtifact(key, {
      content: planDocument({ issueKey: key, planTasks: REQUIREMENTS, requirements: REQUIREMENTS }),
      name: "plan.md",
    }),
  ]);
  const [, , , , messages] = await Promise.all([
    tenAtATime(FLOORS.children, (index) =>
      createIssue({
        force: true,
        parent: key,
        project: PROJECT,
        title: `Child ${index + 1} of ${copyOf}`,
      })
    ),
    tenAtATime(COPY.documents, (index) =>
      createIssueArtifact(key, {
        content: generatedDocument(index + 1, SMALL_DOCUMENT_BLOCKS),
        name: `record-${String(index + 1).padStart(2, "0")}.md`,
      })
    ),
    tenAtATime(COPY.files, (index) =>
      uploadIssueFile(key, {
        bytes: FIGURE_BYTES,
        contentType: "image/png",
        name: `figure-${String(index + 1).padStart(2, "0")}.png`,
      })
    ),
    tenAtATime(COPY.asks, async (index) => {
      const ask = await createAsk(
        key,
        { question: `Which way does part ${index + 1} of ${copyOf} go?` },
        asPlanner
      );
      if (index < FLOORS.waiting) await handAskOn(ask.id, SCALE_READER);
    }),
    tenAtATime(
      FLOORS.threads,
      async (index) =>
        (
          await createMessage(
            key,
            { body: `Thread ${index + 1} a session opens on ${copyOf}.` },
            asPlanner
          )
        ).id
    ),
  ]);
  await writeCommentsThroughApi(key, messages);
  return key;
}

export async function awaitBlockIndexCursor(): Promise<number> {
  const started = Date.now();
  for (;;) {
    const read = (await sql("select count(*) from block_index_event_cursors")).trim();
    if (!/^\d+$/u.test(read)) {
      throw new Error(`the block index's cursors read ${JSON.stringify(read)}, not a count`);
    }
    if (Number(read) > 0) return Date.now() - started;
    if (Date.now() - started > CURSOR_BOUND_MS) {
      throw new Error(
        `the block index wrote no event cursor ${CURSOR_BOUND_MS / 1000} s after the seed began, so the comments written by SQL would start behind it`
      );
    }
    await pause(DRAIN_POLL_MS);
  }
}

export async function awaitBlockIndexDrained(keys: readonly string[]): Promise<number> {
  const issues = `array[${keys.map(sqlLiteral).join(", ")}]`;
  const started = Date.now();
  for (;;) {
    const read = await sql(`
      select (select count(*) from document_block_versions where version is null)
        || '|' || (select count(*) from comment_block_state s join comments c on c.id = s.comment_id
                   where c.issue_key = any(${issues}) and s.owed_at is not null)
        || '|' || (select count(*) from comments where issue_key = any(${issues}) and node_kind is null)
    `);
    const owed = read.split("|").map(Number);
    if (owed.length !== 3 || owed.some((count) => !Number.isInteger(count))) {
      throw new Error(`the block index's backlog read ${JSON.stringify(read)}, not three counts`);
    }
    if (owed.every((count) => count === 0)) return Date.now() - started;
    if (Date.now() - started > DRAIN_BOUND_MS) {
      throw new Error(
        `the block index has not taken in ${keys.join(", ")} ${DRAIN_BOUND_MS / 1000} s after they were written: ${owed[0]} document versions owe their blocks, ${owed[1]} comments owe theirs and ${owed[2]} name no node`
      );
    }
    await pause(DRAIN_POLL_MS);
  }
}

async function expectCopyWritten(key: string): Promise<void> {
  const where = `the copy of ${COPY.census} (${key})`;
  const [issue, asks] = await Promise.all([getIssue(key), listIssueAsks(key)]);
  const artifacts = issue.artifacts ?? [];
  const documents = artifacts.filter((artifact) => artifact.kind === "doc").length;
  const files = artifacts.filter((artifact) => artifact.kind === "image").length;
  const wanted = ROLE_DOCUMENTS + COPY.documents;
  const children = (issue.children ?? []).length;
  if (documents !== wanted || files !== COPY.files || children !== FLOORS.children) {
    throw new Error(
      `${where}'s issue read lists ${documents} documents, ${files} files and ${children} children, where the seed wrote ${wanted}, ${COPY.files} and ${FLOORS.children}`
    );
  }
  const waiting = asks.filter((ask) => ask.waiting_on_person === SCALE_READER).length;
  if (asks.length !== COPY.asks || waiting !== FLOORS.waiting) {
    throw new Error(
      `${where} reads ${asks.length} questions, ${waiting} of them waiting on ${SCALE_READER}, where the seed wrote ${COPY.asks} and ${FLOORS.waiting}`
    );
  }
  console.log(
    `SCALE seed ${COPY.census} as ${key}: ${documents} documents, ${files} files, ${COPY.comments} comments (${FLOORS.replies} replies on one) beside ${FLOORS.threads} messages, ${asks.length} questions (${waiting} waiting on ${SCALE_READER}), ${children} children`
  );
}

export async function seedLargestScaleCopy(): Promise<{
  readonly copy: ScaleCopy;
  readonly reader: string;
}> {
  await createProject({ key: PROJECT, name: "The largest issues" });
  const key = await writeCopy();
  const took = await awaitBlockIndexDrained([key]);
  console.log(
    `SCALE drain: the block index took in the copy of ${COPY.census} in ${took / 1000} s`
  );
  await expectCopyWritten(key);
  return { copy: { census: COPY.census, key }, reader: SCALE_READER };
}

import { randomUUID } from "node:crypto";
import type { Actor } from "@legion/contracts";

import {
  answerAsk,
  baseUrl,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  patchIssue,
  requestApproval,
  userHeaders,
  withOpenedAsk,
} from "./api";
import { authorLiteral } from "./inbox-threads";
import type { BlockSeed } from "./reset";
import {
  awaitBlockIndexCursor,
  awaitBlockIndexDrained,
  tenAtATime,
  writeCommentsWithEvents,
} from "./scale-seed";
import { sqlLiteral } from "./seed";

export const SHAPE = {
  answered: 11,
  asks: 34,
  checks: 49,
  children: 37,
  planTasks: 26,
  posts: 67,
  replies: 120,
  requirements: 42,
} as const;

const PROJECT = "LOAD";

const PERSON: Actor = { id: "alice", kind: "user" };

const SESSIONS: readonly Actor[] = [1, 2, 3, 4].map((number) => ({
  id: `019b1e76-4000-7000-8000-00000000000${number}`,
  kind: "session",
  origin: {
    session_title: `${["Planner", "Implementer", "Tester", "Reviewer"][number - 1]} (load)`,
  },
}));

const SUBJECTS = [
  "the tree read",
  "the view row",
  "the header's band",
  "the first screen",
  "the fold of a row",
  "the keys list",
  "the property sidebar",
  "the thread list",
  "the plan's order",
  "the check's control",
  "the names read",
  "the typeface",
] as const;

const SENTENCES = [
  "A reader sees the same rows in the same order after every reload.",
  "Nothing on the page moves once the first rows are drawn.",
  "The server answers the read in one page, and the page draws it at once.",
  "A count arrives after the rows, and its place is held before it comes.",
  "The test reads the clock on one worker, with nothing else on the machine.",
  "Every word of a row stays in the document, so find in page finds it.",
  "A press on a control draws its view within a frame or two.",
  "The processor is slowed so that a laptop's load is read on a fast machine.",
  "Each reading is taken five times, and the fourth smallest must meet the bound.",
  "A row under the header is not a row in sight.",
] as const;

function nth<T>(list: readonly T[], index: number): T {
  const entry = list[index % list.length];
  if (entry === undefined) throw new Error("an empty list has no entry");
  return entry;
}

export function rowWord(kind: string, index: number): string {
  return `${kind}${String(index + 1).padStart(3, "0")}word`;
}

function words(marker: string, index: number, length: number): string {
  let text = `${marker} ${nth(SUBJECTS, index)}: ${nth(SENTENCES, index)}`;
  for (let added = 1; text.length < length; added += 1) {
    text = `${text} ${nth(SENTENCES, index + added * 3)}`;
  }
  return text;
}

function commentBody(marker: string, index: number): string {
  const opening = words(marker, index, 300 + ((index * 211) % 700));
  const list = [
    `- \`bun run check\` passes on the branch, with ${(index % 5) + 1} warnings that were there before.`,
    `- ${nth(SUBJECTS, index + 1)} answers in ${120 + (index % 9) * 20} ms, against ${400 + (index % 4) * 50} ms before.`,
  ].join("\n");
  return `${opening}\n\n${list}\n\n${nth(SENTENCES, index + 7)}\n`;
}

interface PlannedComment {
  readonly author: Actor;
  readonly body: string;
  readonly id: string;
  readonly replyTo: string | null;
}

function planComments(): PlannedComment[] {
  const comments: PlannedComment[] = [];
  const posts: string[] = [];
  for (let post = 0; post < SHAPE.posts; post += 1) {
    const id = randomUUID();
    posts.push(id);
    comments.push({
      author: post % 3 === 0 ? PERSON : nth(SESSIONS, post),
      body: commentBody(rowWord("post", post), post),
      id,
      replyTo: null,
    });
  }
  for (let reply = 0; reply < SHAPE.replies; reply += 1) {
    comments.push({
      author: reply % 2 === 0 ? PERSON : nth(SESSIONS, reply),
      body: commentBody(rowWord("reply", reply), reply + SHAPE.posts),
      id: randomUUID(),
      replyTo: nth(posts, (reply * 7) % SHAPE.posts),
    });
  }
  return comments;
}

function uuidOrNull(id: string | null): string {
  return id === null ? "null::uuid" : `${sqlLiteral(id)}::uuid`;
}

async function writeComments(key: string, comments: readonly PlannedComment[]): Promise<void> {
  const count = comments.length;
  const entered = comments
    .map(
      (comment, index) =>
        `(${index + 1}, ${uuidOrNull(comment.id)}, ${authorLiteral(comment.author)}, ` +
        `${sqlLiteral(comment.body)}, ${uuidOrNull(comment.replyTo)})`
    )
    .join(",\n");
  const written = await writeCommentsWithEvents(
    key,
    count,
    `entered (n, id, author, body, reply_to) as (values
${entered}
     ),
     written as (
       insert into comments (id, issue_key, author, body, reply_to, answers, ask_id, turn, created_at)
       select id, ${sqlLiteral(key)}, author, body, reply_to, reply_to, null::uuid, null::text,
              now() - (${count} - n) * interval '1 second'
       from entered
       returning id, author, body, reply_to, answers, ask_id, turn, created_at
     )`
  );
  if (written.length !== count) {
    throw new Error(`the seed wrote ${written.length} of its ${count} comments`);
  }
}

interface Written {
  readonly address: string;
}

async function writeNodes(key: string, ops: readonly object[]): Promise<readonly Written[]> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/node-operations`, baseUrl), {
    body: JSON.stringify({ ops }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  if (response.status !== 200) {
    throw new Error(`the seed's node operations: ${response.status} ${await response.text()}`);
  }
  const answer: { readonly nodes: readonly Written[] } = await response.json();
  return answer.nodes;
}

function specDocument(): string {
  return [
    "# The one issue page",
    "",
    `${rowWord("spec", 0)} The page shows an issue's conversation as one outline, and its views as cuts of that outline.`,
    "",
    `${rowWord("spec", 1)} The quoted sentence is the one a person comments on.`,
    "",
  ].join("\n");
}

function planDocument(requirements: readonly string[]): string {
  const blocks = Array.from({ length: SHAPE.planTasks }, (_value, index) => {
    const serves = nth(requirements, index);
    return `:::plan_task{#t${index + 1} serves="${serves}"}\n${words(rowWord("task", index), index, 160)}\n:::`;
  });
  return `How the page is built.\n\n${blocks.join("\n\n")}\n`;
}

export type LoadSeed = { readonly key: string; readonly quietKey: string };

async function seedShape(): Promise<LoadSeed> {
  const started = Date.now();
  await createProject({ key: PROJECT, name: "Load" });
  const cursor = await awaitBlockIndexCursor();
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    spec: specDocument(),
    title: "The one issue page loads within its limits",
  });
  const key = issue.key;
  await patchIssue(key, {
    assignee: "alice",
    labels: ["dispatch", "layout", "redesign"],
    priority: 1,
    status: "in_progress",
  });
  const [, asks] = await Promise.all([
    tenAtATime(SHAPE.children, (index) =>
      createIssue({
        force: true,
        parent: key,
        project: PROJECT,
        title: words(rowWord("child", index), index, 60),
      })
    ),
    tenAtATime(SHAPE.asks, async (index) => {
      const ask = await createAsk(
        key,
        {
          options: ["Keep the place", "Draw it later", "Ask again"].map((label) => ({
            description: nth(SENTENCES, index + label.length),
            label,
          })),
          question: words(rowWord("ask", index), index, 160),
        },
        { actor: nth(SESSIONS, index), as: "agent" }
      );
      return ask.id;
    }),
  ]);
  await tenAtATime(SHAPE.answered, (index) =>
    answerAsk(nth(asks, index), {
      expected_edited_at: null,
      selected: ["Keep the place"],
      text: words(rowWord("answer", index), index, 120),
    })
  );
  const comments = planComments();
  await writeComments(key, comments);
  await createComment(key, {
    anchor: { artifact: "spec", quote: "The quoted sentence is the one a person comments on." },
    body: words(rowWord("ontext", 0), 0, 200),
  });
  withOpenedAsk(
    await requestApproval(
      issue.primary_artifact_id,
      { summary: words(rowWord("review", 0), 0, 80) },
      { actor: nth(SESSIONS, 0), as: "agent" }
    )
  );
  const drained = await awaitBlockIndexDrained([key]);
  const personPosts = comments.filter(
    (comment) => comment.replyTo === null && comment.author.kind === "user"
  );
  const sources = [
    ...asks.slice(0, SHAPE.answered).map((id) => `dispatch://${key}/ask/${id}`),
    ...personPosts.map((post) => `dispatch://${key}/comment/${post.id}`),
  ];
  const requirementOps = Array.from({ length: SHAPE.requirements }, (_value, index) => ({
    kind: "requirement",
    op: "create",
    text: words(rowWord("requirement", index), index, 220),
    under: nth(sources, index),
  }));
  const checkOps = Array.from({ length: SHAPE.checks }, (_value, index) => ({
    fields: { negative_control: nth(SENTENCES, index + 4) },
    kind: "check",
    op: "create",
    serves: [`op:${(index % SHAPE.requirements) + 1}`],
    text: words(rowWord("check", index), index, 180),
  }));
  const nodes = await writeNodes(key, [...requirementOps, ...checkOps]);
  const requirements = nodes.slice(0, SHAPE.requirements).map((node) => node.address);
  await createIssueArtifact(key, { content: planDocument(requirements), name: "plan.md" });
  const quiet = await createIssue({
    force: true,
    project: PROJECT,
    title: "An issue with nothing to count yet",
  });
  await awaitBlockIndexDrained([key, quiet.key]);
  console.log(
    `LOAD seed ${key}: ${SHAPE.requirements} requirements, ${SHAPE.checks} checks, ${SHAPE.planTasks} plan tasks, ${SHAPE.children} children, ${SHAPE.asks} asks (${SHAPE.answered} answered), ${comments.length + 1} comments (${SHAPE.posts} posts, ${SHAPE.replies} replies, 1 on text); cursor ${cursor} ms, drain ${drained} ms, ${Date.now() - started} ms in all`
  );
  return { key, quietKey: quiet.key };
}

export const loadSeed: BlockSeed<LoadSeed> = {
  name: "the one issue page at INFRA-1196's shape",
  params: {},
  run: seedShape,
};

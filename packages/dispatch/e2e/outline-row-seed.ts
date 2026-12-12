import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  declineAsk,
  editArtifact,
  getArtifact,
  getIssueDecisions,
  keepDecision,
} from "./api";
import { awaitBlockAsk } from "./issue-layout-seed-support";
import { specBlockRef } from "./issue-layout-seed-text";

const architect = {
  actor: {
    id: "session-architect",
    kind: "session" as const,
    origin: { session_title: "Architect" },
  },
  as: "agent" as const,
};

export const STORED_ANSWER = "Keep the rail.\n\n  It is 56 px wide -  no wider.\n";

export async function seedOutlineStanding() {
  await createProject({ key: "CORE", name: "Outline rows" });
  const issue = await createIssue({
    force: true,
    project: "CORE",
    spec: "# Spec\n",
    title: "The issue page draws one ordered body",
  });
  const specId = issue.primary_artifact_id;
  if (!specId) throw new Error("the issue has no primary document");
  const slug = (await getArtifact(specId)).slug;
  const ref = (id: string) => specBlockRef(issue.key, id);
  const statements = ["s1", "s2", "s3"].map(
    (id) => `:::requirement{#${id}}\nThe page draws ${id}. It draws nothing else.\n:::`
  );
  const decisions = [
    ["first", `shaped="${ref("s1")}"`],
    [
      "second",
      `shaped="${ref("s1")} ${ref("s2")} ${ref("s3")}" uncertainty="high" uncertainty_reason="The reader has not reviewed it."`,
    ],
    ["kept", `shaped="${ref("s2")}"`],
    ["minor", ""],
    ["replaced", `shaped="${ref("s1")}" replaced="true"`],
  ].map(([id, attributes]) => `:::decision{#${id} ${attributes}}\nThe decision ${id}.\n:::`);
  const answeredBlock =
    '::::ask{#a-answered urgency="med"}\nDoes the built page work for you?\n\n- Works\n- Changes needed\n::::';
  await editArtifact(
    specId,
    {
      ops: [
        {
          op: "insert",
          after: "end",
          markdown: [...statements, answeredBlock, "## Decisions", ...decisions].join("\n\n"),
        },
      ],
    },
    architect
  );
  const entries = (await getIssueDecisions(issue.key)).entries ?? [];
  const kept = entries.find((entry) => entry.document?.block_id === "kept");
  if (!kept?.text_sha256) throw new Error("the kept fixture was not indexed");
  await keepDecision(specId, "kept", kept.text_sha256);
  const open = await createAsk(
    issue.key,
    {
      question: "At which width does the header condense?",
      options: [{ description: "Where the rail fits.", label: "1280 px" }, { label: "1024 px" }],
    },
    architect
  );
  const answered = { id: await awaitBlockAsk(issue.key, "a-answered") };
  await answerAsk(answered.id, {
    expected_edited_at: null,
    selected: ["Changes needed"],
    text: STORED_ANSWER,
  });
  await editArtifact(
    specId,
    {
      ops: [{
        op: "insert",
        into: "block:a-answered",
        markdown: ":::reading{#reading}\nThe reader wants the rail kept.\n:::\n",
      }],
    },
    architect
  );
  const declined = await createAsk(
    issue.key,
    { question: "On a phone, where does the box sit?" },
    architect
  );
  await declineAsk(declined.id, { note: "The release owner decides this one." });
  const other = await createAsk(issue.key, { question: "Another person's answer?" }, architect);
  await answerAsk(other.id, { expected_edited_at: null, text: "Bob's." }, { login: "bob" });
  const quiet = await createAsk(
    issue.key,
    {
      asked_of: "bob",
      question: "At which width does the identity block condense?",
      options: [{ description: "Where the rail fits.", label: "1280 px" }, { label: "1024 px" }],
    },
    architect
  );
  return {
    key: issue.key,
    slug,
    specId,
    open: open.id,
    answered: answered.id,
    declined: declined.id,
    other: other.id,
    quiet: quiet.id,
  };
}

export async function seedOutlineSelection(kind: "statement" | "task" = "statement") {
  await createProject({ key: "CORE", name: "Outline selection" });
  const issue = await createIssue({
    force: true,
    project: "CORE",
    spec: "# Spec\n",
    title: "The outline retains the reader's row",
  });
  const specId = issue.primary_artifact_id;
  if (!specId) throw new Error("the issue has no primary document");
  await editArtifact(
    specId,
    {
      ops: [
        {
          op: "insert",
          after: "end",
          markdown: [
            "The words above the statement.",
            `:::${kind === "task" ? "plan_task" : "requirement"}{#r1}\nA statement of the spec.\n:::`,
            `:::plan_task{#t2}\nThe task below the statement.\n:::`,
          ].join("\n\n"),
        },
      ],
    },
    architect
  );
  const slug = (await getArtifact(specId)).slug;
  const first = await createComment(issue.key, { body: "The first words." });
  const last = await createComment(issue.key, { body: "The last words." });
  return { key: issue.key, slug, specId, first: first.id, last: last.id, node: `${slug}#b-r1` };
}

export async function seedOutlineKinds() {
  const seeded = await seedOutlineSelection();
  const plan = await createIssueArtifact(
    seeded.key,
    {
      name: "plan.md",
      content: ":::requirement{#r1}\nThe page draws no raw source.\n:::\n",
    },
    architect
  );
  const planSlug = plan.artifact.slug;
  await editArtifact(
    seeded.specId,
    {
      ops: [
        { op: "replace", find: "A statement of the spec.", with: "The page draws no raw source." },
        {
          op: "insert",
          after: "end",
          markdown:
            "::::decision{#decision}\nKeep the rail.\n\n:::reading{#reading}\nKeep the rail.\n:::\n::::",
        },
      ],
    },
    architect
  );
  const open = await createAsk(
    seeded.key,
    {
      question: "At which width does the identity block condense?",
      options: [{ description: "Where the rail fits.", label: "1280 px" }, { label: "1024 px" }],
    },
    architect
  );
  const quiet = await createAsk(
    seeded.key,
    {
      asked_of: "bob",
      question: "At which width does the identity block condense?",
      options: [{ description: "Where the rail fits.", label: "1280 px" }, { label: "1024 px" }],
    },
    architect
  );
  return {
    ...seeded,
    planNode: `${planSlug}#b-r1`,
    reading: `${seeded.slug}#b-reading`,
    decision: `${seeded.slug}#b-decision`,
    open: open.id,
    quiet: quiet.id,
  };
}

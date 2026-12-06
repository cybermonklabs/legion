/** States of `e2e/agent-name.stub.e2e.ts`.
 *
 *  `agent-name` is the file's own seed (`agent-name.ts#seed`, through the API and the fake
 *  Envoy's session list): two issues of `AGT` claimed by a running and a stopped session, three
 *  messages and two asks from three sessions on the running one's issue, and two margin comments
 *  on its spec, after which the stopped and the untitled session leave the session list. Its
 *  writes go one after another, in the order the recordings they replaced show them, so every
 *  list the rows read comes back in that order (the seed sends them together). The reader already
 *  holds the spec's read mark at the version the Spec tab shows (plan section 6, the architect's
 *  read-mark decision): the List and Board row opens that spec twice, and its page then sends no
 *  mark and reads nothing back.
 *
 *  `agent-name-long` is one session whose title has no space in it, on an issue of two turns. */
import { defineState } from "../types";

/** The ids of `agent-name.ts`, whose short ids differ in their first eight characters. */
const RUN_ID = "e2e-run-agent";
const STOP_ID = "e2e-stop-agent";
const UNTITLED_ID = "e2e-untitled";

const RUN_STAMPED = "Running agent (stamped)";
const RUN_CURRENT = "Running agent (current)";
const STOP_STAMPED = "Stopped agent (stamped)";

/** A write a session makes, as `agent-name.ts#writer` signs it. */
function writer(id: string, title?: string) {
  return {
    actor: {
      id,
      kind: "session" as const,
      origin: title === undefined ? { tmux: "dev:1.1" } : { session_title: title, tmux: "dev:1.1" },
    },
    as: "agent" as const,
  };
}

export interface AgentNameScene {
  readonly runIssue: string;
  readonly stopIssue: string;
  readonly runAsk: string;
  readonly stopAsk: string;
  readonly runMessage: string;
  readonly stopMessage: string;
  readonly untitledMessage: string;
  readonly runComment: string;
  readonly stopComment: string;
}

export const agentNameState = defineState({
  id: "agent-name",
  fixed: {
    runIssue: "AGT-1",
    runSpecId: "3e1128aa-ff81-4a7b-9b20-e483591f8944",
    runBlockId: "618d9336-edfb-483d-8f64-f641fc6d34da",
    stopIssue: "AGT-2",
    stopSpecId: "e0f487fe-4bf3-4735-8691-a152cbbf7756",
    runAsk: "162cc91a-a44b-43ee-8f65-b27e92b4fb40",
    stopAsk: "337c17bd-3fe2-4161-8fe1-9429d1a33615",
    runMessage: "dcfa2f01-d7da-4866-a8d7-5eb7e8d3b16c",
    stopMessage: "e63e2ba4-fa26-441b-942b-4c91753d5b0a",
    untitledMessage: "ff35a978-d3eb-4b98-9fab-f747cefce1ac",
    runComment: "a041719e-8860-4f82-9244-225e9e21477f",
    stopComment: "9d86c489-8fb8-4fb5-b4eb-f858ec6ff004",
  },
  scene: (ids): AgentNameScene => ({
    runIssue: ids.runIssue,
    stopIssue: ids.stopIssue,
    runAsk: ids.runAsk,
    stopAsk: ids.stopAsk,
    runMessage: ids.runMessage,
    stopMessage: ids.stopMessage,
    untitledMessage: ids.untitledMessage,
    runComment: ids.runComment,
    stopComment: ids.stopComment,
  }),
  make: async ({ agents, api }) => {
    await api.createProject({ key: "AGT", name: "Agents" });
    const runIssue = await api.createIssue({
      project: "AGT",
      spec: "The running agent comments here. The stopped agent comments there.",
      title: "Held by a running agent",
    });
    const stopIssue = await api.createIssue({ project: "AGT", title: "Held by a stopped agent" });
    await api.patchIssue(runIssue.key, { status: "todo" });
    await api.patchIssue(stopIssue.key, { status: "todo" });
    await agents.setLiveSessions([
      { session_id: RUN_ID, title: RUN_CURRENT },
      { session_id: STOP_ID, title: STOP_STAMPED },
      { session_id: UNTITLED_ID, title: "" },
    ]);
    // The running agent's claim is written with a personal token, so its label carries the
    // owner suffix.
    const token = await api.mintAgentToken("agent-name-e2e", "alice");
    await api.claimIssue(stopIssue.key, writer(STOP_ID, STOP_STAMPED));
    await api.claimIssue(runIssue.key, { ...writer(RUN_ID, RUN_STAMPED), token });
    const runMessage = await api.createMessage(
      runIssue.key,
      { body: "Message from the running agent" },
      writer(RUN_ID, RUN_STAMPED)
    );
    const untitledMessage = await api.createMessage(
      runIssue.key,
      { body: "Message from the untitled agent" },
      writer(UNTITLED_ID)
    );
    const stopMessage = await api.createMessage(
      runIssue.key,
      { body: "Message from the stopped agent" },
      writer(STOP_ID, STOP_STAMPED)
    );
    const runAsk = await api.createAsk(
      runIssue.key,
      { question: "Question from the running agent" },
      writer(RUN_ID, RUN_STAMPED)
    );
    const stopAsk = await api.createAsk(
      runIssue.key,
      { question: "Question from the stopped agent" },
      writer(STOP_ID, STOP_STAMPED)
    );
    const runComment = await api.createComment(
      runIssue.key,
      {
        anchor: { artifact: "spec", quote: "comments here" },
        body: "Margin from the running agent",
      },
      writer(RUN_ID, RUN_STAMPED)
    );
    const stopComment = await api.createComment(
      runIssue.key,
      {
        anchor: { artifact: "spec", quote: "comments there" },
        body: "Margin from the stopped agent",
      },
      writer(STOP_ID, STOP_STAMPED)
    );
    await agents.setSessionLive(STOP_ID, false);
    await agents.setSessionLive(UNTITLED_ID, false);
    const [block] = await api.getArtifactBlocks(runIssue.primary_artifact_id);
    if (block === undefined) throw new Error(`the spec of ${runIssue.key} answered no block`);
    // The mark the Spec tab would send, made first so the page sends none (plan section 6).
    await api.putDocumentRead(
      runIssue.primary_artifact_id,
      await api.latestVersion(runIssue.primary_artifact_id)
    );
    return {
      runIssue: runIssue.key,
      runSpecId: runIssue.primary_artifact_id,
      runBlockId: block.id,
      stopIssue: stopIssue.key,
      stopSpecId: stopIssue.primary_artifact_id,
      runAsk: runAsk.id,
      stopAsk: stopAsk.id,
      runMessage: runMessage.id,
      stopMessage: stopMessage.id,
      untitledMessage: untitledMessage.id,
      runComment: runComment.id,
      stopComment: stopComment.id,
    };
  },
});

export interface AgentNameLongScene {
  readonly issue: string;
  readonly reply: string;
  readonly root: string;
  readonly title: string;
}

/** A session title with no space in it: an id, a snake_case name. */
export const LONG_TITLE = "INFRA_440_implementer_round_2_resumed_ok";

export const agentNameLongState = defineState({
  id: "agent-name-long",
  fixed: {
    issue: "AGT-1",
    specId: "2caf493b-82bf-4072-a7c8-745edb485b64",
    root: "0d3dc606-8431-4462-8ac9-6207f7f3669e",
    reply: "b23a5b94-6e58-4719-b571-2328d3c7e308",
  },
  scene: (ids): AgentNameLongScene => ({
    issue: ids.issue,
    reply: ids.reply,
    root: ids.root,
    title: LONG_TITLE,
  }),
  make: async ({ agents, api }) => {
    await api.createProject({ key: "AGT", name: "Agents" });
    const issue = await api.createIssue({ project: "AGT", title: "Long agent name" });
    await agents.setLiveSessions([{ session_id: RUN_ID, title: LONG_TITLE }]);
    const root = await api.createMessage(
      issue.key,
      { body: "Root turn" },
      writer(RUN_ID, LONG_TITLE)
    );
    const reply = await api.createMessage(
      issue.key,
      { body: "Reply turn", in_reply_to: root.id },
      writer(RUN_ID, LONG_TITLE)
    );
    return {
      issue: issue.key,
      specId: issue.primary_artifact_id,
      root: root.id,
      reply: reply.id,
    };
  },
});

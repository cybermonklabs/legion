/** The state of the three layout families (`e2e/inbox-approval-layout.stub.e2e.ts`,
 *  `e2e/issue-header-layout.stub.e2e.ts` and `e2e/layout-rule.stub.e2e.ts`): the review corpus and
 *  the stress layer over it, which `e2e/layout-seed.ts#seedLayoutStress` writes. The seed writes
 *  what the API refuses (CORE's four-digit issue numbers, the aged issue's times, the corpus's
 *  delivery settings, by `e2e/seed.ts` and `e2e/review-seed.ts`), so `make` calls it as the
 *  families' seed did, and then reads back every id the server minted that an entry names
 *  (`LAYOUT_STRESS_READS`), each from a read the pages make or the answer that holds it.
 *
 *  The browser rows are served the ids of `fixed` (`e2e/stub/stub-test.ts`), and the value test
 *  the ones `make` reads back (`e2e/stub/answers/values.ts`). `fixed.seededAt` is a fixed moment,
 *  and the rows pin the page clock a minute after it, so each relative time a page draws reads
 *  the same in every run. */
import { expectTimeout } from "../../../expect-timeout";
import type { LayoutSeed } from "../../../layout-routes";
import { SESSION_GROUP_NAME } from "../../../layout-seed-texts";
import { sessionIds } from "../../../session-ids";
import { defineState, type IdMap, type StateHarness } from "../types";

/** One id the server mints that an entry names, and where `make` reads it once the seed has run:
 *  a read (as a function of the ids read before it) and the place of the id in its answer. */
export interface LayoutStressIdRead {
  readonly name: string;
  readonly path: (ids: IdMap) => string;
  readonly query?: Readonly<Record<string, string>>;
  /** A JSON pointer into the answer, whose `[field=value]` step picks the element of a list whose
   *  field holds that value (`[field=null]` one whose field is null). */
  readonly at: string;
}

/** An issue key as an id name's tail: `CORE-6229` is `Core6229`. */
export const keyName = (key: string): string =>
  key.replace(/^(.)(.*)-/, (_, first: string, rest: string) => `${first}${rest.toLowerCase()}`);

const read = (
  name: string,
  path: string | ((ids: IdMap) => string),
  at: string,
  query?: Readonly<Record<string, string>>
): LayoutStressIdRead => ({
  name,
  path: typeof path === "string" ? () => path : path,
  at,
  ...(query === undefined ? {} : { query }),
});

/** The minted block ids of document `doc`, by their place in its `/blocks` list; a task's, a
 *  check's and a requirement's id is its own name, which the document writes. */
const blocks = (doc: string, places: readonly number[]): LayoutStressIdRead[] =>
  places.map((place) =>
    read(`${doc}Block${place}`, (ids) => `/api/v1/artifacts/${ids[doc]}/blocks`, `/${place}/id`)
  );

/** The issues whose spec an answer names: the workspace's and the review corpus's, the stress
 *  layer's from CORE-6216 on, and OPS's. */
const ISSUE_KEYS = [
  ...Array.from({ length: 24 }, (_, index) => `CORE-${index + 1}`),
  ...Array.from({ length: 14 }, (_, index) => `CORE-${6216 + index}`),
  ...[2, 3, 4, 5, 6, 8, 10, 15, 16].map((number) => `OPS-${number}`),
];

const ANSWERED = { limit: "50", offset: "0" };

export const LAYOUT_STRESS_READS: readonly LayoutStressIdRead[] = [
  read("parentIssueKey", (ids) => `/api/v1/issues/${ids.issue}`, "/parent"),
  ...[2, 6217, 6218, 6219, 6220].map((number) =>
    read(
      `childCore${number}`,
      (ids) => `/api/v1/issues/${ids.issue}`,
      `/children/[key=CORE-${number}]/key`
    )
  ),
  ...ISSUE_KEYS.map((key) =>
    read(`spec${keyName(key)}`, `/api/v1/issues/${key}`, "/primary_artifact_id")
  ),
  read("requirementsCore1", "/api/v1/issues/CORE-1", "/artifacts/[name=requirements.md]/id"),
  read("planCore1", "/api/v1/issues/CORE-1", "/plan_artifact_id"),
  read("verificationCore1", "/api/v1/issues/CORE-1", "/verification_artifact_id"),
  // The agent's `choices.md`, whose `decision` block `d1` records the issue's decision.
  read("choicesCore1", "/api/v1/issues/CORE-1", "/artifacts/[name=choices.md]/id"),
  read("verificationCore6229", "/api/v1/issues/CORE-6229", "/verification_artifact_id"),
  read("runbookId", "/api/v1/projects/CORE/artifacts/runbook", "/id"),
  read(
    "agentArtifactId",
    (ids) => `/api/v1/agents/${ids.agentSession}/artifacts/${ids.agentArtifactSlug}`,
    "/id"
  ),
  ...blocks("specCore1", [0, 1, 2, 3, 4, 5, 6]),
  ...blocks("requirementsCore1", [0, 2, 4]),
  ...blocks("planCore1", [0, 2, 4]),
  ...blocks("verificationCore1", [0, 2, 4, 6]),
  // The decision's one paragraph, which cites the spec block the decision shapes.
  read(
    "choicesCore1Paragraph",
    (ids) => `/api/v1/artifacts/${ids.choicesCore1}/blocks`,
    "/[type=paragraph]/id"
  ),
  ...blocks("runbookId", [0, 1]),
  read("askCore1", "/api/v1/issues/CORE-1/asks", "/[state=open]/id", { state: "all" }),
  read("tableAskCore1", "/api/v1/issues/CORE-1/asks", "/[state=answered]/id", { state: "all" }),
  ...["CORE-6222", "CORE-6223", "CORE-6224", "CORE-6225", "CORE-6226", "CORE-6227"]
    .concat(["OPS-1", "CORE-4", "CORE-5"])
    .map((key) => read(`ask${keyName(key)}`, "/api/v1/inbox", `/[issue_key=${key}]/id`)),
  read("replyCore6222", "/api/v1/inbox", "/[issue_key=CORE-6222]/thread/replies/0/id"),
  read("replyCore6223", "/api/v1/inbox", "/[issue_key=CORE-6223]/thread/replies/0/id"),
  read("askRunbook", "/api/v1/inbox", "/[issue_key=null]/id"),
  read("askCore6221", "/api/v1/me/answers", "/rows/0/ask_id", ANSWERED),
  read("shipAsk", "/api/v1/me/answers", "/rows/2/ask_id", ANSWERED),
  read(
    "checkResultCore1",
    "/api/v1/issues/CORE-1/results",
    "/checks/[block_id=c-routes]/results/0/id"
  ),
  read("mentionCommentCore6221", "/api/v1/issues/CORE-6221/comments", "/0/id"),
  read("mentionReplyCore6221", "/api/v1/issues/CORE-6221/comments", "/0/deliveries/0/reply_id"),
  read("reviewingCommentCore3", "/api/v1/issues/CORE-3/comments", "/0/id"),
  read("thanksCommentCore3", "/api/v1/issues/CORE-3/comments", "/1/id"),
  read("mentionCommentCore3", "/api/v1/issues/CORE-3/comments", "/2/id"),
  read("mentionReplyCore3", "/api/v1/issues/CORE-3/comments", "/2/deliveries/0/reply_id"),
  read("standDownMessage", `/api/v1/agents/${sessionIds.planner}/messages`, "/0/message/id"),
  read(
    "standDownReply",
    `/api/v1/agents/${sessionIds.planner}/messages`,
    "/0/message/deliveries/0/reply_id"
  ),
  read("howFarMessage", `/api/v1/agents/${sessionIds.planner}/messages`, "/1/message/id"),
  read(
    "howFarReply",
    `/api/v1/agents/${sessionIds.planner}/messages`,
    "/1/message/deliveries/0/reply_id"
  ),
  read(
    "standDownTester",
    (ids) => `/api/v1/broadcasts/${ids.broadcast}`,
    `/recipients/[session_id=${sessionIds.tester}]/message/id`
  ),
  read(
    "standDownObserver",
    (ids) => `/api/v1/broadcasts/${ids.broadcast}`,
    `/recipients/[session_id=${sessionIds.observer}]/message/id`
  ),
  // The Delivery session group the seed creates as alice; the timeline lists every group.
  read(
    "sessionGroup",
    "/api/v1/delivery/timeline",
    `/session_groups/[name=${SESSION_GROUP_NAME}]/id`
  ),
];

/** Resolves `at` in `body`, a `[field=value]` step picking a list's element by a field. */
export function resolveIdPlace(body: unknown, at: string): unknown {
  let here: unknown = body;
  for (const raw of at.split("/").slice(1)) {
    if (here === null || typeof here !== "object") return undefined;
    const pick = /^\[([^=]+)=(.*)\]$/.exec(raw);
    if (pick === null) {
      here = (here as Record<string, unknown>)[raw];
      continue;
    }
    if (!Array.isArray(here)) return undefined;
    const [, field = "", value = ""] = pick;
    here = here.find((item: unknown) => {
      if (item === null || typeof item !== "object") return false;
      const held = (item as Record<string, unknown>)[field];
      return value === "null" ? held === null : String(held) === value;
    });
  }
  return here;
}

/** The stress layer's ids on the real server: the seed's own, then each of `LAYOUT_STRESS_READS`,
 *  each read once however many ids it holds. */
async function readLayoutStressIds(api: StateHarness["api"], seed: LayoutSeed): Promise<IdMap> {
  const ids: Record<string, string> = {
    agentArtifactSlug: seed.agentArtifactSlug,
    agentSession: seed.agentSession,
    broadcast: seed.broadcast,
    deliveryQuery: seed.deliveryQuery,
    inboxApproval: seed.inboxApproval,
    issue: seed.issue,
    issueArtifactSlug: seed.issueArtifactSlug,
    machine: seed.machine,
    person: seed.person,
    pipelineAt: seed.pipelineAt,
    priority: seed.priority,
    project: seed.project,
    projectDocumentSlug: seed.projectDocumentSlug,
    seededAt: seed.seededAt,
  };
  const headers = await api.userHeaders("alice");
  const answers = new Map<string, Promise<unknown>>();
  for (const { at, name, path, query } of LAYOUT_STRESS_READS) {
    const url = new URL(path(ids), api.baseUrl);
    for (const [key, value] of Object.entries(query ?? {})) url.searchParams.set(key, value);
    let answer = answers.get(url.href);
    if (answer === undefined) {
      answer = fetch(url, { headers }).then(async (response) => {
        if (!response.ok) throw new Error(`GET ${url.pathname}${url.search}: ${response.status}`);
        return response.json();
      });
      answers.set(url.href, answer);
    }
    const id = resolveIdPlace(await answer, at);
    if (typeof id !== "string") {
      throw new Error(`layout-stress: GET ${url.pathname}${url.search} holds no id at ${at}`);
    }
    ids[name] = id;
  }
  return ids;
}

// Typed by `IdMap` rather than by the fixed map's keys: `make` answers what the reads found, and
// throws on any read that holds no id, so every name of the fixed map is filled.
export const layoutStressState = defineState<IdMap, LayoutSeed>({
  id: "layout-stress",
  fixed: {
    agentArtifactSlug: "layout-stress-screenshot-of-the-issue-header-at-1280-png",
    agentSession: "019a5200-0008-7a00-8000-000000000008",
    broadcast: "5c2a22ae-ea31-4a41-bb6e-2f95abf2ab3a",
    deliveryQuery: "from=2024-06-01T00%3A00%3A00Z&to=2024-06-02T00%3A00%3A00Z",
    inboxApproval: "7fe17dba-705a-46ad-90a1-94428c0dfe89",
    issue: "CORE-1",
    parentIssueKey: "CORE-6216",
    childCore2: "CORE-2",
    childCore6217: "CORE-6217",
    childCore6218: "CORE-6218",
    childCore6219: "CORE-6219",
    childCore6220: "CORE-6220",
    issueArtifactSlug: "requirements-md",
    machine: "build-host",
    person: "alice",
    pipelineAt: "2026-10-02T12:00:00Z",
    priority: "every-change-that-reaches-the-build-fleet-is-verified-before-a-person-reads-it",
    project: "CORE",
    projectDocumentSlug: "runbook",
    seededAt: "2026-12-04T17:56:30.899Z",
    specCore1: "74ef996e-eb74-4682-ae9e-fa26d061c4fa",
    specCore2: "fc2e1310-4408-433b-9d12-7bc61a7382d3",
    specCore3: "12f98442-920a-4e79-aa9c-3691089fba4c",
    specCore4: "4228d54b-f140-4b37-842e-fe1bc68a101c",
    specCore5: "d3e5eb8d-f4e0-46f4-b6ed-3a2c47002d4c",
    specCore6: "5efcd98d-6986-4134-bac8-2b2294807ddc",
    specCore7: "01e782bd-d794-498b-b073-f4c176acca8b",
    specCore8: "bb1cefde-b923-4111-8aca-2657f4c16d27",
    specCore9: "cce88619-dac2-4736-9c76-d77bc9ff39a2",
    specCore10: "d5bbaf15-a114-418d-ab0a-d646f44f1028",
    specCore11: "5d306624-3bda-414c-b21e-20240613b1d7",
    specCore12: "797d183f-c73f-4186-b1d8-c7c707487049",
    specCore13: "c8dd4541-c0c6-4834-840a-f242255277cd",
    specCore14: "7c1e4b95-8c45-4431-8835-a4418ef5c6d1",
    specCore15: "af565b62-00df-44b9-9ae1-3ebd272f1625",
    specCore16: "b3b7fd42-165b-467c-8147-17a0d76575f7",
    specCore17: "ae2623f8-d631-40c9-a074-a2a31b1ebb0a",
    specCore18: "22edf379-b32e-421f-8255-c7b764db675c",
    specCore19: "0393851a-a683-47eb-a53f-c9942df9b671",
    specCore20: "01706566-fc61-425a-981c-de89e8e1c561",
    specCore21: "8e10f522-5147-4174-bc75-c6de87339072",
    specCore22: "e21ce43c-817c-4354-b2c0-bf2d1fcfffc9",
    specCore23: "e0e999a9-3876-443d-b6aa-4c66030a36cd",
    specCore24: "31629233-1b78-43ae-bf29-eab5d4fa74c5",
    specCore6216: "ece60cb0-96a1-4e66-938a-a62a7e0ee80c",
    specCore6217: "cea7bc6c-d728-4b10-ad7d-36729dd08232",
    specCore6218: "a1b7864b-640e-42ab-9d32-8072ab276e1d",
    specCore6219: "d0e79aab-1a97-467f-816e-19dad9b91044",
    specCore6220: "d6cb8d65-6962-46c4-9f87-487376c2c57e",
    specCore6221: "3bf8c75c-8647-4184-b275-01f4593f694d",
    specCore6222: "4c6cea21-fc62-40d7-8e1f-c5e92e4864d7",
    specCore6223: "32f94973-3087-4c88-9f09-0d053cfb72ab",
    specCore6224: "46a8429d-8124-4a7b-9796-df696a7b3304",
    specCore6225: "7f477b4f-8aaf-4955-bfcf-87177820061f",
    specCore6226: "24f762a0-2375-4643-94bf-9139ea5f9428",
    specCore6227: "a458a602-ce1f-4477-a8e0-a037ac2068fa",
    specCore6228: "25d7b03b-ff31-498e-8b68-a62831ec8331",
    specCore6229: "002e6651-fe32-4c21-8ae7-3972ef03fa9b",
    specOps2: "ca336cad-3260-4d43-a1da-18c655518a72",
    specOps3: "0a691a15-9209-4a84-a766-10fac91c1125",
    specOps4: "07bf7040-95e9-4ce1-b05e-d68efd1ba429",
    specOps5: "33b4719b-f0e3-4b27-9b1e-cc2db75429c5",
    specOps6: "d39ffb47-f5fc-4204-a3f1-e53f254d8116",
    specOps8: "b32ee756-26cb-42d8-b350-9a8b371105a4",
    specOps10: "785192d8-543d-44f4-aacf-09a046ba3662",
    specOps15: "6174f881-e51f-4cc5-ab6a-cdee8216096c",
    specOps16: "3874f856-e30f-4c4f-b80d-f245bc386125",
    requirementsCore1: "f006a6bb-427f-4c05-9e90-9d7831ca38c8",
    planCore1: "f21eb890-fac9-4909-8e81-caaa8de0b05d",
    verificationCore1: "0f87d58f-601a-4ad4-aed0-a89ef85d6bbd",
    choicesCore1: "20e9eb04-b9c6-4427-874c-5d4321b84952",
    verificationCore6229: "c71dcbbe-add6-41e4-b203-87f77e8fbe7a",
    runbookId: "3d92efed-b3de-459b-8867-6b70a2bddf44",
    agentArtifactId: "f7984245-de8c-4aad-ac04-d2b78865c829",
    specCore1Block0: "421bb3b1-64e6-4737-9153-2d27ed09f8af",
    specCore1Block1: "a4b287cc-e53f-433d-b4de-74567108c444",
    specCore1Block2: "bfee3c08-b629-4978-9093-dce6ff18d2d3",
    specCore1Block3: "1f4a9f61-ff6e-4fd5-8f49-a314d9317fd9",
    specCore1Block4: "e8cd612c-75ee-43db-9dc9-ba0ab947e049",
    specCore1Block5: "e8cf19ee-ceb7-481e-820c-c779d201a015",
    specCore1Block6: "711fd5a3-314f-4e20-a692-4afba58e9c8f",
    requirementsCore1Block0: "2fac2f97-8154-4705-92ab-fba84cfb466c",
    requirementsCore1Block2: "89338639-fd4b-4270-99d8-4dc12e94434f",
    requirementsCore1Block4: "1eaa0ab5-1cd2-4a53-9487-d648e84a3de7",
    planCore1Block0: "dd3a92eb-040a-48d5-a70a-1ab8d44d5bda",
    planCore1Block2: "ad71df8f-36e3-4253-9358-d0524273e98b",
    planCore1Block4: "d566e060-fade-4235-b830-024354d7d584",
    verificationCore1Block0: "fb99592d-0c20-49f3-afc4-e0f6056e2571",
    verificationCore1Block2: "2502a860-3aae-4f50-bd86-e49e0e08be3b",
    verificationCore1Block4: "4d3da99d-5bd8-4fd7-9033-fb060019a8a4",
    verificationCore1Block6: "3472a450-ea3c-4874-9f22-48901b5f4a14",
    choicesCore1Paragraph: "283ed8c6-8de7-4aa3-9970-7b40f7da0ac3",
    runbookIdBlock0: "938cf645-cd9f-4eff-be7c-c9540d377968",
    runbookIdBlock1: "890cf9f7-8220-432e-9921-bdaba66e597c",
    askCore1: "e3d6142a-6c94-4317-bd31-3ce54bf4cbc8",
    tableAskCore1: "1bd937ff-c78d-45eb-acf4-3d05cf55f33b",
    askCore6222: "01e3cd71-cbb2-4c8d-a8a3-0e9190126d75",
    askCore6223: "b02c4923-2758-42b5-b27e-ffb8b34189a7",
    askCore6224: "8edaf916-6339-42b7-840e-2a385f5b4b30",
    askCore6225: "fd4db8d7-f2e7-43f5-88d0-c4c0afbc2415",
    askCore6226: "b01ce286-45d2-459e-a692-66a24214a8ee",
    askCore6227: "53a8fd4f-48fd-4de1-9ed1-dbd296c4ad9c",
    askOps1: "264712b9-b097-4ee7-b54b-9433a0a62683",
    askCore4: "b9edb029-641f-42ed-8772-bde0e7bc823d",
    askCore5: "6223ac2e-725a-46ca-bbdc-cf8025b03356",
    replyCore6222: "e830c7ec-eefc-457f-90f3-0bed4f7741ae",
    replyCore6223: "b1ccef08-ee43-4909-8249-aee1484ae19d",
    askRunbook: "ffece564-45b4-4c53-9534-ccfdbf098e9b",
    askCore6221: "daece256-a80f-435e-966e-41ad1826a195",
    shipAsk: "7d6c62f3-0020-405e-92d6-021c3317497b",
    checkResultCore1: "07f5a310-7591-485b-9daa-3b32e26b4d72",
    mentionCommentCore6221: "d2194c6e-9a5b-4a14-ba4f-d9695225a16b",
    mentionReplyCore6221: "4505f677-5903-42da-808c-862e77381a01",
    reviewingCommentCore3: "b6641cd2-b829-4046-8647-f4602eda31d4",
    thanksCommentCore3: "2bdd8206-90b9-459b-8b06-91593a07ccf7",
    mentionCommentCore3: "21b58498-6953-454b-a556-301af56cbb63",
    mentionReplyCore3: "95e1c1b5-9c16-4019-8bcd-c860ac281012",
    standDownMessage: "3bcb125c-5742-404a-bcec-c31642df7def",
    standDownReply: "0dae1aac-fda7-403b-a1f6-86f61f99e049",
    howFarMessage: "790f8ccc-17cf-4a7f-8135-25fe11eae844",
    howFarReply: "c681bf54-fe5b-4451-bab5-7687d9b9c316",
    standDownTester: "05759262-cf2c-46b7-bc69-e9e6a2ef3281",
    standDownObserver: "4a186210-87ba-4801-abd9-99e568829528",
    sessionGroup: "00000000-0000-4000-8000-000000000701",
    headSeqCore1: "21",
  },
  relations: (ids) => ({
    ancestors: {
      [ids.issue]: [ids.parentIssueKey],
      ...Object.fromEntries(
        [
          ids.childCore2,
          ids.childCore6217,
          ids.childCore6218,
          ids.childCore6219,
          ids.childCore6220,
        ].map((key) => [key, [ids.issue, ids.parentIssueKey]])
      ),
    },
  }),
  scene: (ids): LayoutSeed => ({
    agentArtifactSlug: ids.agentArtifactSlug,
    agentSession: ids.agentSession,
    broadcast: ids.broadcast,
    deliveryQuery: ids.deliveryQuery,
    // Done's answered ask of 160-character options: the reader's newest answer (`me/answers`).
    doneAnswered: ids.askCore6221,
    inboxApproval: ids.inboxApproval,
    issue: ids.issue,
    issueArtifactSlug: ids.issueArtifactSlug,
    machine: ids.machine,
    person: ids.person,
    pipelineAt: ids.pipelineAt,
    priority: ids.priority,
    project: ids.project,
    projectDocumentSlug: ids.projectDocumentSlug,
    // The marks the review corpus wrote before any row (`markWhatTheShotPagesRead`): the Planner's
    // reply to the broadcast, and the workflow issue's spec at its one version.
    readMarks: {
      agents: { [sessionIds.planner]: [ids.standDownReply] },
      documents: { [ids.specCore1]: 1 },
    },
    seededAt: ids.seededAt,
  }),
  make: async (harness) => {
    const seed = await harness.layoutSeed.seedLayoutStress({ boundMs: expectTimeout });
    const ids = await readLayoutStressIds(harness.api, seed);
    // The stress issue's read mark at its head, which the Conversation's dwell would send, made
    // first so the page sends none (`issue-conversation`). It is the reader's own state, so it
    // moves no issue and no list another row reads.
    const [head] = await harness.api.getIssueEvents(seed.issue, { limit: 1, order: "desc" });
    if (head === undefined) throw new Error(`layout-stress: ${seed.issue} answered no event`);
    await harness.api.putIssueState(seed.issue, { last_read_seq: head.seq });
    return { ...ids, headSeqCore1: String(head.seq) };
  },
});

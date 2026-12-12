/** States of `e2e/table-controls.stub.e2e.ts`:
 *
 *  - `table-controls`: `table-controls.ts#seedSurfaces`, the six issues of CORE with their asks,
 *    labels and thread, the three artifacts of the first, and the priority with the BOOKS work
 *    beside it, which every page on the bar's slots is read over;
 *  - `table-controls-phone-list` and `table-controls-phone-options`:
 *    `table-controls.ts#seedPhoneBar` of 26 and of 4 asks, which the phone Inbox's own rows read.
 *
 *  Each writes the words of `e2e/table-controls-texts.ts`, which the real-stack seeds write too,
 *  one write after another, so every key and every list's order is the same on each run; the
 *  entries name the keys (`CORE-1` to `CORE-6`, `BOOKS-1` to `BOOKS-3`) and the priority's id as
 *  the server makes them, and `make` refuses a run that made others. The thread is
 *  `inbox-threads.ts#seedCommentThread`'s, the harness helper the seed calls. `table-controls`
 *  waits until the server's search items worker has indexed its whole seed
 *  (`seed.searchItemsCurrent`), since the bar's rows search it. */
import {
  BOOKS_PROJECT,
  PHONE_BAR,
  type PhoneBarScene,
  phoneBarQuestion,
  SURFACE_ARTIFACTS,
  SURFACE_LOOSE_WORK,
  SURFACE_PARKED_WORK,
  SURFACE_PRIORITY,
  SURFACE_PRIORITY_WORK,
  SURFACE_PROJECT,
  SURFACE_SESSION,
  SURFACE_THREAD,
  SURFACE_TITLES,
  type SurfaceScene,
  surfaceArtifactContent,
  surfaceLabels,
  surfaceQuestion,
} from "../../../table-controls-texts";
import { defineState, type StateHarness } from "../types";

/** The id the server gives the priority, which it makes from the title. */
export const SURFACE_PRIORITY_ID = "keep-the-books-whole";

/** Refuses a key the entries do not name. */
function expectKey(made: string, expected: string): string {
  if (made !== expected)
    throw new Error(`the seed made ${made} where the entries name ${expected}`);
  return made;
}

/** The reply under a thread's root, which `seedCommentThread` does not hand back. */
async function replyUnder(api: StateHarness["api"], issueKey: string, root: string) {
  const reply = (await api.listComments(issueKey)).find(({ reply_to }) => reply_to === root);
  if (reply === undefined) throw new Error(`no reply under the thread ${root} on ${issueKey}`);
  return reply.id;
}

export const tableControlsState = defineState({
  id: "table-controls",
  fixed: {
    core1Spec: "77b0ced1-e3b2-421c-98ac-f6959c20160e",
    core2Spec: "5e8c6741-84bb-4493-83b4-e520b7643be2",
    core3Spec: "8f06cce0-b099-48de-a734-4be6ecc5871c",
    core4Spec: "293b5523-4740-429d-a8a3-3adc66a2d534",
    core5Spec: "917a7ee4-9c57-400b-89e2-5a3ceb9731a7",
    core6Spec: "a407173d-20ee-420c-a9a9-0a7bd2d555ed",
    core1Ask: "db7d76ac-2f2b-4039-9436-28c08b44e10c",
    core2Ask: "34b1f6df-ffa4-4169-9296-79669f85ed38",
    core3Ask: "c425308c-4215-470f-b1f9-c1a2d18da9b4",
    core4Ask: "289715ba-cbef-4448-b740-f41125e7a225",
    core5Ask: "fcdce070-fcad-4274-b45c-5ad0eff22ed4",
    core6Ask: "3644cc87-7c14-4e62-afda-32f781507285",
    threadRoot: "4c38bed8-1fda-4252-ac61-f50af0b9c23b",
    threadReply: "3befd276-8de9-4d8e-8ecc-3bfe8bec19cc",
    plan: "14fb2a4e-2a53-4050-bd0c-090eb35efd01",
    notes: "8f229a1e-b351-4cb8-81f4-2e593bb6e6f1",
    budget: "88a6b9e9-ce2b-4b76-88e6-82119709b5d0",
    books1Spec: "29541e20-387c-40b0-bb75-302ccc171c05",
    books2Spec: "190b81b3-1018-4379-b03f-5235e710db32",
    books3Spec: "7cd84291-8a9f-4f06-919f-ad1756041b9e",
  },
  scene: (): SurfaceScene => ({
    issue: `${SURFACE_PROJECT.key}-1`,
    priority: SURFACE_PRIORITY_ID,
    project: SURFACE_PROJECT.key,
  }),
  make: async ({ api, inboxThreads, seed }) => {
    await api.createProject(SURFACE_PROJECT);
    const specs: string[] = [];
    const asks: string[] = [];
    let threadRoot = "";
    for (const [index, title] of SURFACE_TITLES.entries()) {
      const issue = await api.createIssue({ project: SURFACE_PROJECT.key, title });
      expectKey(issue.key, `${SURFACE_PROJECT.key}-${index + 1}`);
      await api.patchIssue(issue.key, { labels: surfaceLabels(index), status: "todo" });
      if (index === 0) {
        threadRoot = await inboxThreads.seedCommentThread(
          issue.key,
          SURFACE_THREAD.root,
          SURFACE_THREAD.reply
        );
      }
      const ask = await api.createAsk(
        issue.key,
        { question: surfaceQuestion(title) },
        SURFACE_SESSION
      );
      specs.push(issue.primary_artifact_id);
      asks.push(ask.id);
    }
    const first = `${SURFACE_PROJECT.key}-1`;
    const threadReply = await replyUnder(api, first, threadRoot);
    const artifacts: string[] = [];
    for (const name of SURFACE_ARTIFACTS) {
      const made = await api.createIssueArtifact(first, {
        content: surfaceArtifactContent(name),
        name,
      });
      artifacts.push(made.artifact.id);
    }
    await api.createProject(BOOKS_PROJECT);
    const priority = await api.createPriority(SURFACE_PRIORITY);
    expectKey(priority.id, SURFACE_PRIORITY_ID);
    const book = async (place: number, title: string) => {
      const issue = await api.createIssue({ project: BOOKS_PROJECT.key, title });
      expectKey(issue.key, `${BOOKS_PROJECT.key}-${place}`);
      return issue;
    };
    const work = await book(1, SURFACE_PRIORITY_WORK.title);
    await api.patchIssue(work.key, { advances: [priority.id], status: "in_progress" });
    const loose = await book(2, SURFACE_LOOSE_WORK.title);
    await api.patchIssue(loose.key, { status: "in_progress" });
    const parked = await book(3, SURFACE_PARKED_WORK.title);
    await api.patchIssue(parked.key, { advances: [priority.id], status: "backlog" });
    const books = [work, loose, parked].map(({ primary_artifact_id }) => primary_artifact_id);
    await seed.searchItemsCurrent();
    const id = (list: readonly string[], at: number) => {
      const held = list[at];
      if (held === undefined) throw new Error(`the seed made no id at ${at}`);
      return held;
    };
    return {
      core1Spec: id(specs, 0),
      core2Spec: id(specs, 1),
      core3Spec: id(specs, 2),
      core4Spec: id(specs, 3),
      core5Spec: id(specs, 4),
      core6Spec: id(specs, 5),
      core1Ask: id(asks, 0),
      core2Ask: id(asks, 1),
      core3Ask: id(asks, 2),
      core4Ask: id(asks, 3),
      core5Ask: id(asks, 4),
      core6Ask: id(asks, 5),
      threadRoot,
      threadReply,
      plan: id(artifacts, 0),
      notes: id(artifacts, 1),
      budget: id(artifacts, 2),
      books1Spec: id(books, 0),
      books2Spec: id(books, 1),
      books3Spec: id(books, 2),
    };
  },
});

/** The phone Inbox's seed of `count` asks: its issue's spec, its thread, and each ask by its
 *  place, `ask0` the open one and `ask<n>` the one asked `n`th after it. */
async function makePhoneBar(
  { api, inboxThreads }: StateHarness,
  count: number
): Promise<Record<string, string>> {
  await api.createProject(SURFACE_PROJECT);
  const issue = await api.createIssue({ project: SURFACE_PROJECT.key, title: PHONE_BAR.title });
  expectKey(issue.key, `${SURFACE_PROJECT.key}-1`);
  await api.patchIssue(issue.key, { priority: PHONE_BAR.priority });
  const threadRoot = await inboxThreads.seedCommentThread(
    issue.key,
    PHONE_BAR.thread.root,
    PHONE_BAR.thread.reply
  );
  const asks: Record<string, string> = {};
  for (let index = 0; index < count; index++) {
    const question = index === 0 ? PHONE_BAR.question : phoneBarQuestion(index);
    const ask = await api.createAsk(
      issue.key,
      { question, urgency: PHONE_BAR.urgency },
      SURFACE_SESSION
    );
    asks[`ask${index}`] = ask.id;
  }
  return {
    spec: issue.primary_artifact_id,
    threadRoot,
    threadReply: await replyUnder(api, issue.key, threadRoot),
    ...asks,
  };
}

/** The phone Inbox's scene: its issue and its open ask, the first of `count`. */
function phoneBarScene(ids: Record<string, string>, count: number): PhoneBarScene {
  return {
    count,
    id: ids.ask0 ?? "",
    issue: `${SURFACE_PROJECT.key}-1`,
    question: PHONE_BAR.question,
  };
}

/** The ask ids of the 26-ask recording, by place from the open one. */
const PHONE_LIST_ASKS = [
  "3592e894-abca-472b-9d41-0776f9873b54",
  "3cf51074-d18e-4e25-8a99-ed9c64742195",
  "32733902-49b8-4caa-84dd-2e8f5dfefbdd",
  "f1bb8db5-2e08-4d3e-94e0-7079555d26a3",
  "b406c89d-571e-4cd1-82dd-e7d3d24998b7",
  "7a8873fb-1486-416c-8c40-e21a78d93e28",
  "480f3701-6805-49c7-8511-6149989bdab8",
  "e70785cf-cd20-4e19-845a-84b97f9ab3d3",
  "17f3323c-f3e7-4425-a0e4-151bba82f3c0",
  "93d17bf2-a248-4cec-bc91-13b1a53d4c4d",
  "82d1fa36-b9d5-40f8-a514-0ca54cca5856",
  "831fadbf-7386-47f2-8c14-5ff2a20588a9",
  "c10d334b-3ab7-407b-a546-c9d22ab9ddbd",
  "6652bfeb-59f0-4024-9b85-4d15b5a2e7ca",
  "2027ef3f-3584-4f3c-8538-46eddc42a3d0",
  "3e4c57c0-5cdf-4efc-bd4a-eb19453cea39",
  "eb151383-7d9b-426d-9f5f-5a5cee402cda",
  "38038e04-95bc-49dc-98c0-ac7cd51ea8a0",
  "805cb56d-4076-4818-89a9-e315551bd81b",
  "1a6edfe3-4370-4972-9104-d8f0c48b51a2",
  "b2ac3cf7-ec05-4919-a911-4297a7caf230",
  "d5e5b86f-8f02-48a8-aba0-5024ab8e3ac1",
  "d90e770a-dae0-4346-a4a0-88ec88975333",
  "355bf5b5-f8bb-467b-816b-bbaf90484c6f",
  "836f82ac-1bac-41a8-a174-7ddfe6547fdb",
  "21d11de2-e968-4129-80c8-0c907b048fb6",
] as const;

export const PHONE_LIST_COUNT = PHONE_LIST_ASKS.length;

export const tableControlsPhoneListState = defineState({
  id: "table-controls-phone-list",
  fixed: {
    spec: "99f0c07d-ab1e-45a1-a40b-14bd60119aaa",
    threadRoot: "ff49ab97-6802-4d06-9a53-003675c55a80",
    threadReply: "e191612a-f0d4-40d8-b3bb-cbf81c9ca448",
    ...Object.fromEntries(PHONE_LIST_ASKS.map((id, place) => [`ask${place}`, id])),
  } as Record<string, string>,
  scene: (ids): PhoneBarScene => phoneBarScene(ids, PHONE_LIST_COUNT),
  make: (harness) => makePhoneBar(harness, PHONE_LIST_COUNT),
});

/** The ask ids of the 4-ask recording, by place from the open one. */
const PHONE_OPTIONS_ASKS = [
  "2f01c59d-94a9-46b8-81b4-0412eacfbaf6",
  "bc91f6ef-d2e7-4c66-ba92-98c081cb665c",
  "f937d0d0-d6a6-4089-b205-576556e1b5fd",
  "4d7be216-8766-4a28-b8fd-1b5b3ff9c377",
] as const;

export const PHONE_OPTIONS_COUNT = PHONE_OPTIONS_ASKS.length;

export const tableControlsPhoneOptionsState = defineState({
  id: "table-controls-phone-options",
  fixed: {
    threadRoot: "bab0000d-0106-419c-9602-0aa25ca0d687",
    threadReply: "bdae4742-a559-43d2-adc5-010a36bc8a6d",
    ...Object.fromEntries(PHONE_OPTIONS_ASKS.map((id, place) => [`ask${place}`, id])),
  } as Record<string, string>,
  scene: (ids): PhoneBarScene => phoneBarScene(ids, PHONE_OPTIONS_COUNT),
  make: (harness) => makePhoneBar(harness, PHONE_OPTIONS_COUNT),
});

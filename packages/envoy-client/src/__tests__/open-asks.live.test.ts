import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import type { AskV2 } from "@legion/contracts/dispatch-api-v2";
import { WHOLE_LIST_PAGE } from "@legion/contracts/whole-list";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import {
  dispatchCliLive,
  type UploadedDocument,
  useDispatchCliDirectories,
} from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";
import { bearerCredential } from "../bearer";
import { DispatchClient } from "../dispatch-http";

const PERSON = "alice";
const ASKER = "session-open-asks-live";
const PROJECT = "OPENASKS";
const OPEN = 212;
const AT_ONCE = 12;
const TEST_MS = 120_000;
const LAST_OF_PAGE = WHOLE_LIST_PAGE - 1;

const directories = useDispatchCliDirectories();

const MOVES = [
  ["one of page 1, and one joins", [40]],
  ["a dozen at the head, and a dozen join", places(0, 12)],
  ["a dozen that end at the page's edge, and a dozen join", places(LAST_OF_PAGE - 11, 12)],
  ["a dozen on both sides of the edge, and a dozen join", places(LAST_OF_PAGE - 5, 12)],
  ["the row that both pages hold, and one joins", [LAST_OF_PAGE]],
] as const;

function places(from: number, count: number): readonly number[] {
  return Array.from({ length: count }, (_, index) => from + index);
}

const oldestFirst = (left: AskV2, right: AskV2): number =>
  Date.parse(left.created_at) - Date.parse(right.created_at) || (left.id < right.id ? -1 : 1);

describe.skipIf(!dispatchStackEnabled)("the open asks of a real Dispatch", () => {
  let stack: DispatchStack | undefined;
  let issue = "";
  let open: AskV2[] = [];
  let asked = 0;

  const { asMachine, asPerson, createIssue } = dispatchCliLive({
    stack: () => stack,
    session: ASKER,
    person: PERSON,
    spec: "# Design\n\nThe design, as it stands.\n",
    directories,
  });

  const ask = (route: string): Promise<AskV2> => {
    asked += 1;
    return asMachine<AskV2>("POST", route, {
      question: `Question ${asked}?`,
      actor: { kind: "session", id: ASKER },
    });
  };

  const answer = (id: string): Promise<unknown> =>
    asPerson("PUT", `/api/v2/asks/${id}/state`, {
      state: "answered",
      text: "Yes.",
      expected_edited_at: null,
    });

  async function askUntil(count: number): Promise<void> {
    while (open.length < count) {
      const made = await Promise.all(
        Array.from({ length: Math.min(AT_ONCE, count - open.length) }, () =>
          ask(`/api/v2/issues/${issue}/asks`)
        )
      );
      open.push(...made);
    }
    open.sort(oldestFirst);
  }

  function readerWith(moves: () => Promise<void>): {
    readonly client: DispatchClient;
    readonly offsets: string[];
  } {
    if (stack === undefined) throw new Error("the Dispatch stack did not start");
    const offsets: string[] = [];
    let moved: Promise<void> | undefined;
    const movesBeforePageTwo = async (
      ...[input, init]: Parameters<typeof fetch>
    ): Promise<Response> => {
      const url = new URL(input instanceof Request ? input.url : input);
      const offset = url.searchParams.get("offset");
      if (offset !== null && offset !== offsets.at(-1)) offsets.push(offset);
      if (offsets.length > 1) {
        moved ??= moves();
        await moved;
      }
      return fetch(input, init);
    };
    const client = new DispatchClient(
      stack.url,
      bearerCredential(stack.token),
      Object.assign(movesBeforePageTwo, { preconnect: fetch.preconnect }),
      { deadlineMs: TEST_MS }
    );
    return { client, offsets };
  }

  async function replace(answered: readonly number[]): Promise<void> {
    const gone = new Set(answered.map((place) => open[place]?.id ?? ""));
    await Promise.all([...gone].map(answer));
    open = open.filter(({ id }) => !gone.has(id));
    await askUntil(OPEN);
  }

  beforeAll(async () => {
    useRowGuard(600_000);
    stack = await startDispatchStack({ work: directories.stack });
    await asPerson("POST", "/api/v2/projects", { key: PROJECT, name: `${PROJECT} project` });
    issue = (await createIssue(PROJECT, "Read every open ask")).key;
  }, 600_000);

  beforeEach(async () => {
    useRowGuard(300_000);
    await askUntil(OPEN);
  }, 300_000);

  afterAll(async () => {
    await stack?.stop();
  }, 60_000);

  test.each(MOVES)(
    "the open asks of a project come out once each when these are answered between the pages: %s",
    async (_move, answered) => {
      useRowGuard(TEST_MS);
      const { client, offsets } = readerWith(() => replace(answered));

      const { asks, count } = await client.openAsksForProject(PROJECT);

      expect(asks.map(({ id }) => id)).toEqual(open.map(({ id }) => id));
      expect(count).toBe(OPEN);
      expect(offsets).toEqual(["0", "199", "0", "199"]);
    },
    TEST_MS
  );

  test(
    "the open asks of a session come out as they stood at a past time, in one reading, whatever is written between the pages",
    async () => {
      useRowGuard(TEST_MS);
      const stood = open.map(({ id }) => id);
      const { as_of: asOf } = await readerWith(async () => {}).client.openAsks(ASKER);
      const { client, offsets } = readerWith(() => replace(places(0, 12)));

      const past = await client.openAsks(ASKER, { asOf });

      expect(past.asks.map(({ id }) => id)).toEqual(stood);
      expect(past.as_of).toBe(asOf);
      expect(offsets).toEqual(["0", "199"]);
    },
    TEST_MS
  );

  test(
    "an ask under a P1 parent comes out first, and one on a project's document has no priority",
    async () => {
      useRowGuard(TEST_MS);
      const parent = await createIssue(PROJECT, "The P1 parent");
      await asPerson("PATCH", `/api/v1/issues/${parent.key}`, { priority: 1 });
      const child = await createIssue(PROJECT, "Its child, with no priority", parent.key);
      const { artifact } = await asPerson<UploadedDocument>(
        "POST",
        `/api/v1/projects/${PROJECT}/artifacts`,
        { name: "runbook.md", content: "# Runbook\n\nThe steps.\n" }
      );
      const onDocument = await ask(`/api/v2/artifacts/${artifact.id}/asks`);
      const onChild = await ask(`/api/v2/issues/${child.key}/asks`);

      const { asks } = await readerWith(async () => {}).client.openAsksForProject(PROJECT);

      expect(asks.map(({ id }) => id)).toEqual([
        onChild.id,
        ...open.map(({ id }) => id),
        onDocument.id,
      ]);
      expect(asks[0]).toMatchObject({
        priority: null,
        resolved_priority: 1,
        priority_from: parent.key,
      });
      expect(asks.at(-1)).toMatchObject({
        priority: null,
        resolved_priority: null,
        priority_from: null,
      });
      await answer(onChild.id);
      await answer(onDocument.id);
    },
    TEST_MS
  );

  test(
    "the open asks of an issue come out once each when a dozen are answered and a dozen join between the pages",
    async () => {
      useRowGuard(TEST_MS);
      const { client, offsets } = readerWith(() => replace(places(0, 12)));

      const asks = await client.listIssueAsks(issue, "open");

      expect(asks.map(({ id }) => id)).toEqual(open.map(({ id }) => id));
      expect(offsets).toEqual(["0", "199", "0", "199"]);
    },
    TEST_MS
  );
});

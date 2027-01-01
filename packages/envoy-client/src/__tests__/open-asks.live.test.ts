import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import type { OpenAsksResponse } from "@legion/contracts";
import type { AskListV2, AskV2 } from "@legion/contracts/dispatch-api-v2";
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

interface AskTimes {
  readonly from: string;
  readonly to: string;
  readonly quiet: string;
  readonly end: string;
  readonly brief: AskV2;
  readonly late: AskV2;
}

interface SinceCase {
  readonly since: string;
  readonly asOf?: string;
  readonly to?: string;
  readonly openedSince: boolean;
  readonly found: readonly AskV2[];
}

function microsecondAfter(at: string): string {
  const [whole = "", fraction = ""] = at.replace("Z", "").split(".");
  const micros = BigInt(Date.parse(`${whole}Z`)) * 1_000n + BigInt(fraction.padEnd(6, "0")) + 1n;
  const second = new Date(Number(micros / 1_000n)).toISOString().slice(0, 19);
  return `${second}.${String(micros % 1_000_000n).padStart(6, "0")}Z`;
}

const SINCE_CASES: readonly (readonly [string, (times: AskTimes) => SinceCase])[] = [
  [
    "an ask opened and answered between the two times is found, and one opened before them is not",
    ({ from, to, brief }) => ({ since: from, asOf: to, to, openedSince: true, found: [brief] }),
  ],
  [
    "no ask opened between the two times",
    ({ to, quiet }) => ({ since: to, asOf: quiet, to: quiet, openedSince: false, found: [] }),
  ],
  [
    "an ask opened at T itself: since with as_of=T counts it, and to=T leaves it out",
    ({ quiet, late: { created_at: at } }) => ({
      since: quiet,
      asOf: at,
      to: at,
      openedSince: true,
      found: [],
    }),
  ],
  [
    "an ask opened at T itself: to one microsecond after T finds it, as since with as_of=T does",
    ({ quiet, late }) => ({
      since: quiet,
      asOf: late.created_at,
      to: microsecondAfter(late.created_at),
      openedSince: true,
      found: [late],
    }),
  ],
  [
    "at the present, an answered and an open ask opened since",
    ({ from, brief, late }) => ({ since: from, openedSince: true, found: [brief, late] }),
  ],
  [
    "at the present, no ask opened since",
    ({ end }) => ({ since: end, openedSince: false, found: [] }),
  ],
];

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

  describe.each([
    ["project", "SINCEPROJ"],
    ["author_session", "SINCESESS"],
  ])("since of the old route beside from and to of the new one, by %s", (scope, project) => {
    const asker = `session-${project.toLowerCase()}`;
    const owner = scope === "project" ? project : asker;
    let times: AskTimes | undefined;

    beforeAll(async () => {
      useRowGuard(TEST_MS);
      await asPerson("POST", "/api/v2/projects", { key: project, name: `${project} project` });
      const { key } = await createIssue(project, "Asks of two times");
      const { client } = readerWith(async () => {});
      const now = async (): Promise<string> => (await client.openAsksForProject(project)).as_of;
      const opened = (question: string): Promise<AskV2> =>
        asMachine<AskV2>("POST", `/api/v2/issues/${key}/asks`, {
          question,
          actor: { kind: "session", id: asker },
        });
      await opened("Opened before from?");
      const from = await now();
      const brief = await opened("Opened and answered between from and to?");
      await answer(brief.id);
      const to = await now();
      const quiet = await now();
      const late = await opened("Opened after to?");
      times = { from, to, quiet, end: await now(), brief, late };
    }, TEST_MS);

    test.each(SINCE_CASES)(
      "%s",
      async (_case, caseOf) => {
        useRowGuard(TEST_MS);
        if (times === undefined) throw new Error("the asks of two times were not made");
        const { since, asOf, to, openedSince, found } = caseOf(times);
        const past = new URLSearchParams({ [scope]: owner, since });
        if (asOf !== undefined) past.set("as_of", asOf);
        const window = new URLSearchParams({ [scope]: owner, state: "all", sort: "created_at" });
        window.set("from", since);
        if (to !== undefined) window.set("to", to);

        const before = await asMachine<OpenAsksResponse>("GET", `/api/v1/asks/open?${past}`);
        const after = await asMachine<AskListV2>("GET", `/api/v2/asks?${window}`);

        expect({
          openedSince: before.opened_since,
          found: (after.items ?? []).map(({ id }) => id),
        }).toEqual({ openedSince, found: found.map(({ id }) => id) });
      },
      TEST_MS
    );
  });
});

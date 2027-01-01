import { describe, expect, test } from "bun:test";
import { mkdirSync, readdirSync, readFileSync, utimesSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { LedgerState } from "../delivery-ledger";
import { type FollowLists, type FollowPayload, hostRecord } from "./records";
import { savedFollows, takeFollowsOfEnvoyAgent } from "./saved-follows";

const KEPT = "notifications.team.kept";
const LEFT = "notifications.team.left";
const NEW = "notifications.team.new";
const ROLE_ONLY = "notifications.team.role-only";
const INBOX = "notifications.agent.ses_follows";
const BINDING = { sessionId: "ses_follows", journalId: "ses_follows" };

const scratch = temporaryDirectories("saved-follows");

/** A session whose plugin saved KEPT and LEFT, and which ran beside `envoy-agent` then. */
function session(asked: object | string | undefined, saved = true) {
  const file = join(scratch(), "envoy-asked.json");
  const written = (content: object | string, at: number): void => {
    writeFileSync(file, typeof content === "string" ? content : JSON.stringify(content));
    utimesSync(file, at, at);
  };
  if (asked !== undefined) written(asked, 1);
  const changes: FollowPayload[] = saved
    ? [
        {
          operation: "replace",
          topics: [INBOX, KEPT, LEFT],
          asked: [KEPT, LEFT],
          rowTaken: true,
          since: { [KEPT]: 1, [LEFT]: 2, [ROLE_ONLY]: 3 },
        },
      ]
    : [];
  const view = () => ({
    records: changes.map((change) => ({
      raw: "",
      record: hostRecord(BINDING, "follow-change", change, 1),
    })),
  });
  const logged: string[] = [];
  return {
    file,
    logged,
    written,
    changes,
    follows: () => savedFollows(view()),
    asked: () => JSON.parse(readFileSync(file, "utf8")) as unknown,
    take: (
      row: readonly string[] | undefined | Error,
      save = async (change: FollowPayload): Promise<void> => void changes.push(change)
    ) =>
      takeFollowsOfEnvoyAgent(view(), {
        file,
        session: BINDING.sessionId,
        row: async () => {
          if (row instanceof Error) throw row;
          return row;
        },
        save,
        log: (message) => logged.push(message),
      }),
  };
}

describe("a saved line that ends a wide form and the topic before it", () => {
  const WIDE = `${KEPT}.>`;
  const ended = [KEPT, WIDE];
  test.each<{
    readonly what: string;
    readonly asked: readonly string[];
    readonly removed: FollowLists & { readonly unlessAsked?: readonly string[] };
    readonly left: LedgerState;
  }>([
    {
      what: "keeps the topic that was asked for by its name since",
      asked: [KEPT],
      removed: { topics: ended, unlessAsked: [KEPT] },
      left: { topics: [KEPT], asked: [KEPT], unfollowed: [WIDE] },
    },
    {
      what: "ends both where nobody asked for the topic by its name",
      asked: [WIDE],
      removed: { topics: ended, unlessAsked: [KEPT] },
      left: { topics: [], unfollowed: ended },
    },
    {
      what: "ends both where it names both",
      asked: [KEPT, WIDE],
      removed: { topics: ended },
      left: { topics: [], unfollowed: ended },
    },
  ])("$what", ({ asked, removed, left }) => {
    const changes: readonly FollowPayload[] = [
      { operation: "change", added: { topics: ended }, removed: {} },
      { operation: "change", added: { asked }, removed: {} },
      { operation: "change", added: { unfollowed: ended }, removed },
    ];
    const records = changes.map((change) => ({
      raw: "",
      record: hostRecord(BINDING, "follow-change", change, 1),
    }));
    expect(savedFollows({ records }).state).toEqual(left);
  });
});

describe("a saved removal by Dispatch", () => {
  const ISSUE = "notifications.dispatch.issue.CORE-2";
  const WIDE = `${ISSUE}.>`;
  const both = [ISSUE, WIDE];
  const asked = (topics: readonly string[], at: number) => ({
    at,
    change: { operation: "change", added: { topics, asked: topics }, removed: {} } as const,
  });
  const ended = (at: number, mark: { readonly byDispatch?: true }) => ({
    at,
    change: {
      operation: "change",
      added: { unfollowed: both },
      removed: { topics: both, ...mark },
    } as const,
  });
  const removal = (at: number) => ended(at, { byDispatch: true });
  const gone = { topics: [], unfollowed: both };

  test.each<{
    readonly what: string;
    readonly lines: readonly { readonly at: number; readonly change: FollowPayload }[];
    readonly left: LedgerState;
  }>([
    {
      what: "is passed over whole for a topic that was asked for more than two seconds after it",
      lines: [asked(both, 10_000), removal(7_999)],
      left: { topics: both, asked: both },
    },
    {
      what: "ends a topic that was asked for two seconds after it",
      lines: [asked(both, 10_000), removal(8_000)],
      left: gone,
    },
    {
      what: "is compared with the last ask for a topic, and not with the first",
      lines: [asked(both, 1_000), asked(both, 20_000), removal(10_000)],
      left: { topics: both, asked: both },
    },
    {
      what: "is compared with the newest ask, also where the line of an older one stands after it",
      lines: [asked(both, 20_000), asked(both, 10_000), removal(15_000)],
      left: { topics: both, asked: both },
    },
    {
      what: "is not compared with an ask from before the topic was last left",
      lines: [asked(both, 90_000), ended(30_000, {}), asked(both, 40_000), removal(50_000)],
      left: gone,
    },
    {
      what: "ends one topic of its line and leaves the other, each by its own last ask",
      lines: [asked(both, 1_000), asked([ISSUE], 20_000), removal(10_000)],
      left: { topics: [ISSUE], asked: [ISSUE], unfollowed: [WIDE] },
    },
    {
      what: "knows an ask in the other spelling of the topic",
      lines: [
        asked(both, 1_000),
        asked(["notifications.dispatch.issue.CORE.CORE-2"], 20_000),
        removal(10_000),
      ],
      left: {
        topics: ["notifications.dispatch.issue.CORE.CORE-2", ISSUE],
        asked: [ISSUE, "notifications.dispatch.issue.CORE.CORE-2"],
        unfollowed: [WIDE],
      },
    },
    {
      what: "keeps no topic from an unsubscribe of the agent that stands after it",
      lines: [asked(both, 20_000), removal(10_000), ended(21_000, {})],
      left: gone,
    },
    {
      what: "ends the topic where its line has no mark, as an older build writes it",
      lines: [asked(both, 20_000), ended(10_000, {})],
      left: gone,
    },
  ])("$what", ({ lines, left }) => {
    const records = lines.map(({ at, change }) => ({
      raw: "",
      record: hostRecord(BINDING, "follow-change", change, at),
    }));
    expect(savedFollows({ records }).state).toEqual(left);
  });
});

describe("what a session follows when its plugin runs again after envoy-agent", () => {
  test("a topic that the agent left there stays left, and one that it followed there stays", async () => {
    const { take, follows, asked } = session({
      topics: [NEW],
      refused: [{ topic: "nonsense", reason: "no such topic" }],
      role: "reviewer",
      session: BINDING.sessionId,
      conversations: [BINDING.sessionId],
      lost: "envoy-news:1",
      news: [{ id: "envoy-news:1", text: "the role went" }],
      instance: "instance-1",
    });

    expect(await take([KEPT, NEW, ROLE_ONLY])).toBeTrue();

    const saved = follows();
    expect({ state: saved.state, asked: saved.asked, position: saved.position }).toEqual({
      state: { topics: [INBOX, KEPT, NEW], asked: [KEPT, NEW], rowTaken: true },
      asked: [KEPT, NEW],
      position: { resume: undefined, follows: { [KEPT]: 1, [ROLE_ONLY]: 3 }, ended: undefined },
    });
    expect(asked()).toEqual({
      role: "reviewer",
      session: BINDING.sessionId,
      conversations: [BINDING.sessionId],
      lost: "envoy-news:1",
      news: [{ id: "envoy-news:1", text: "the role went" }],
      instance: "instance-1",
      taken_over: true,
    });
  });

  test("a topic that it left there, and that the listener still has, is owed as an unfollow; a role that it gave back stays in the file", async () => {
    const role = "notifications.role.reviewer";
    const { take, follows, asked } = session({ topics: [NEW], leaving: [LEFT, NEW, role] });

    await take([KEPT, LEFT, NEW, role]);

    expect(follows().state).toEqual({
      topics: [INBOX, KEPT, NEW],
      asked: [KEPT, NEW],
      unfollowed: [LEFT],
      rowTaken: true,
    });
    expect(asked()).toEqual({ leaving: [role], taken_over: true });
  });

  test("a topic that it followed there and the listener has not yet stays", async () => {
    const { take, follows } = session({ topics: [NEW] });
    await take([KEPT, LEFT]);
    expect(follows().state?.topics).toEqual([INBOX, KEPT, LEFT, NEW]);
  });

  test("the other form of a topic counts as the same topic", async () => {
    const { take, follows } = session({
      topics: ["notifications.dispatch.issue.INFRA.INFRA-1"],
      leaving: ["notifications.dispatch.issue.INFRA-1"],
    });
    await take([KEPT]);
    expect(follows().state?.topics).toEqual([
      INBOX,
      KEPT,
      "notifications.dispatch.issue.INFRA.INFRA-1",
    ]);
  });

  test("a row that is empty ends every saved topic but the session's own address", async () => {
    const { take, follows } = session({});
    await take([]);
    expect(follows().state?.topics).toEqual([INBOX]);
  });

  test("where the listener has no row, the saved topics stay, less those that the agent was leaving", async () => {
    const { take, follows } = session({ topics: [NEW], leaving: [LEFT] });
    await take(undefined);
    expect(follows().state?.topics).toEqual([INBOX, KEPT, NEW]);
  });

  test("where the listener does not answer, the list and the file stay, and the next try does it", async () => {
    const { take, follows, asked } = session({ topics: [NEW] });

    await expect(take(new Error("no answer"))).rejects.toThrow("no answer");
    expect(follows().state?.topics).toEqual([INBOX, KEPT, LEFT]);
    expect(asked()).toEqual({ topics: [NEW] });

    await take([KEPT, NEW]);
    expect(follows().state?.topics).toEqual([INBOX, KEPT, NEW]);
  });

  test("a process that ends before or after the list is saved leads to the same list at the next start", async () => {
    const before = session({ topics: [NEW], leaving: [LEFT] });
    const row = [KEPT, LEFT, NEW];
    await expect(
      before.take(row, () => Promise.reject(new Error("the process ended")))
    ).rejects.toThrow("the process ended");
    await before.take(row);

    const after = session({ topics: [NEW], leaving: [LEFT] });
    const unmarked = readFileSync(after.file, "utf8");
    await after.take(row);
    const once = after.follows();
    writeFileSync(after.file, unmarked);
    await after.take(row);

    expect(after.follows()).toEqual(once);
    expect(before.follows()).toEqual(once);
    expect(after.asked()).toEqual({ taken_over: true });
  });

  test("a start that finds the mark, or no file, reads no row and changes nothing", async () => {
    for (const asked of [{ taken_over: true, topics: [NEW] }, undefined]) {
      const { take, follows } = session(asked);
      expect(await take(new Error("the row is not asked for"))).toBeFalse();
      expect(follows().state?.topics).toEqual([INBOX, KEPT, LEFT]);
    }
  });

  test("a session with no saved list gets one without the mark, so its start follows the whole row", async () => {
    const { take, follows } = session({ topics: [NEW] }, false);
    await take([KEPT, NEW]);
    expect(follows().state).toEqual({ topics: [NEW], asked: [NEW] });
  });

  test("a file that cannot be opened stops the start, so that the next try reads it", async () => {
    const { file, take, changes } = session(undefined);
    mkdirSync(file);

    await expect(take([KEPT])).rejects.toThrow();

    expect(changes).toHaveLength(1);
  });

  test("the file is replaced whole, and nothing else stays beside it", async () => {
    const { take, file } = session({ topics: [NEW] });
    await take([KEPT]);
    expect(readdirSync(dirname(file))).toEqual(["envoy-asked.json"]);
  });

  describe("where the saved lines hold more than the list was made from", () => {
    const AGAIN = "notifications.team.again";
    const LATE = "notifications.team.late";
    const WROTE_FILE = 10_000;
    interface Line {
      readonly id: string;
      readonly at: number;
      readonly change: FollowPayload;
    }
    const ask = (id: string, at: number, ...topics: readonly string[]): Line => ({
      id,
      at,
      change: { operation: "change", added: { topics, asked: topics }, removed: {} },
    });
    const leave = (id: string, at: number, ...topics: readonly string[]): Line => ({
      id,
      at,
      change: {
        operation: "change",
        added: { unfollowed: topics },
        removed: { topics, asked: topics },
      },
    });
    const viewOf = (lines: readonly Line[]) => ({
      records: lines.map(({ id, at, change }) => ({
        raw: "",
        record: hostRecord(BINDING, "follow-change", change, at, id),
      })),
    });
    const topicsOf = (lines: readonly Line[]) =>
      [...(savedFollows(viewOf(lines)).state?.topics ?? [])].sort();
    const listFrom = async (
      lines: readonly Line[],
      {
        asked = { topics: [] },
        row,
        id = "list",
      }: {
        readonly asked?: object;
        readonly row: readonly string[];
        readonly id?: string;
      }
    ): Promise<Line> => {
      const file = join(scratch(), "envoy-asked.json");
      writeFileSync(file, JSON.stringify(asked));
      utimesSync(file, WROTE_FILE / 1_000, WROTE_FILE / 1_000);
      const made: FollowPayload[] = [];
      await takeFollowsOfEnvoyAgent(viewOf(lines), {
        file,
        session: BINDING.sessionId,
        row: async () => row,
        save: async (change) => void made.push(change),
        log: () => undefined,
      });
      const [change] = made;
      if (change === undefined) throw new Error("no list was saved");
      return { id, at: 30_000, change };
    };
    const before = [ask("old", 1_000, KEPT, LEFT, AGAIN)];

    test("what another process saved meanwhile counts on top of the list: a follow, a leave, and a follow of a topic that the agent left there", async () => {
      const list = await listFrom(before, { asked: { leaving: [AGAIN] }, row: [KEPT, LEFT] });
      const meanwhile = [ask("new", 20_000, LATE, AGAIN), leave("gone", 21_000, LEFT)];
      expect(topicsOf([...before, list])).toEqual([KEPT, LEFT]);
      expect(topicsOf([...before, ...meanwhile, list])).toEqual([AGAIN, KEPT, LATE].sort());
      expect(topicsOf([...before, list, ...meanwhile])).toEqual([AGAIN, KEPT, LATE].sort());
    });

    test.each([
      ["stays where it was asked for after envoy-agent wrote its file", 10_001, [KEPT, LATE]],
      ["goes where it was asked for before that", 9_999, [KEPT]],
    ])("a topic that the listener's row does not have %s", async (_, at, topics) => {
      const lines = [ask("old", 1_000, KEPT), ask("late", at, LATE)];
      const list = await listFrom(lines, { asked: { leaving: [LATE] }, row: [KEPT] });
      expect(topicsOf([...lines, list])).toEqual([...topics].sort());
    });

    test("a list that was taken over from older state after envoy-agent wrote its file says nothing of when its topics were asked for", async () => {
      const taken: Line = {
        id: "taken",
        at: 20_000,
        change: { operation: "replace", topics: [KEPT, LEFT], asked: [KEPT, LEFT] },
      };
      const list = await listFrom([taken], { row: [KEPT] });
      expect(topicsOf([taken, list])).toEqual([KEPT]);
    });

    test("of two lists from the same state of the file, the one whose line comes first counts, also where the other one names an older record", async () => {
      const lines = [ask("old", 1_000, KEPT, LEFT), ask("more", 2_000, LATE)];
      const first = await listFrom(lines, { row: [KEPT, LEFT], id: "first" });
      const second = await listFrom(lines.slice(0, 1), { row: [KEPT], id: "second" });
      expect(topicsOf([...lines, first, second])).toEqual([KEPT, LEFT]);
      expect(topicsOf([...lines, second, first])).toEqual([KEPT, LATE]);
    });

    test("where the record that the list names is gone, the list counts where its line stands", async () => {
      const list = await listFrom(before, { row: [KEPT] });
      expect(topicsOf([ask("new", 20_000, LATE), list])).toEqual([KEPT]);
    });
  });

  const ASKED = { topics: [NEW], instance: "instance-1" };
  const later: FollowPayload = {
    operation: "change",
    added: { topics: [LEFT], asked: [LEFT] },
    removed: { topics: [NEW], asked: [NEW] },
  };

  test("a second process of the session that makes the list late takes back nothing that the agent did since", async () => {
    const { take, follows, changes, asked } = session(ASKED);
    const isHeld = Promise.withResolvers<void>();
    const late = take([KEPT, NEW], async (change) => {
      await isHeld.promise;
      changes.push(change);
    });
    await take([KEPT, NEW]);
    changes.push(later);

    isHeld.resolve();
    await late;

    expect([...(follows().state?.topics ?? [])].sort()).toEqual([INBOX, KEPT, LEFT].sort());
    expect(asked()).toEqual({ instance: "instance-1", taken_over: true });
  });

  test("where the mark is not there at the next start, the list is not made again, and the mark is", async () => {
    const { take, follows, changes, asked, written } = session(ASKED);
    await take([KEPT, NEW]);
    changes.push(later);
    written(ASKED, 1);

    expect(await take(new Error("the row is not read again"))).toBeFalse();

    expect([...(follows().state?.topics ?? [])].sort()).toEqual([INBOX, KEPT, LEFT].sort());
    expect(asked()).toEqual({ instance: "instance-1", taken_over: true });
  });

  test("the same words that envoy-agent wrote at a later time make the list new again", async () => {
    const { take, follows, changes, written } = session(ASKED);
    await take([KEPT, NEW]);
    changes.push(later);
    written(ASKED, 2);

    expect(await take([KEPT, NEW])).toBeTrue();

    expect([...(follows().state?.topics ?? [])].sort()).toEqual([INBOX, KEPT, NEW].sort());
  });

  test("a file that envoy-agent wrote while the list was saved is not marked", async () => {
    const { take, changes, asked, written } = session(ASKED);
    const next = { topics: [LEFT], instance: "instance-1" };

    await take([KEPT, NEW], async (change) => {
      changes.push(change);
      written(next, 2);
    });

    expect(asked()).toEqual(next);
  });

  test("a file of another session stays as it is, and so does the list", async () => {
    const other = { topics: [NEW], session: "ses_other" };
    const { take, changes, asked } = session(other);

    expect(await take(new Error("the row is not read"))).toBeFalse();

    expect({ saved: changes.length, asked: asked() }).toEqual({ saved: 1, asked: other });
  });

  test("a name with a last .> is followed with the topic before it, also where the agent left that one before", async () => {
    const wide = `${NEW}.>`;
    const { take, follows } = session({ topics: [wide], leaving: [NEW], session: "ses_follows" });

    await take([KEPT, LEFT, NEW, wide]);

    expect(follows().state).toEqual({
      topics: [INBOX, KEPT, LEFT, NEW, wide],
      asked: [KEPT, LEFT, wide],
      rowTaken: true,
    });
  });

  test("where the words of the file are damaged, the row stands for it, once", async () => {
    const { take, follows, changes, logged, file } = session('{"topics":["');
    const row = [INBOX, KEPT, NEW, "notifications.role.reviewer"];

    expect(await take(row)).toBeTrue();
    const first = follows().state;
    changes.push(later);

    expect(await take(new Error("the row is not read again"))).toBeFalse();
    expect({
      first,
      after: [...(follows().state?.topics ?? [])].sort(),
      logged: logged.length,
    }).toEqual({
      first: { topics: [INBOX, KEPT, NEW], asked: [KEPT], rowTaken: true },
      after: [INBOX, KEPT, LEFT].sort(),
      logged: 1,
    });
    expect(readFileSync(file, "utf8")).toBe('{"topics":["');
  });
});

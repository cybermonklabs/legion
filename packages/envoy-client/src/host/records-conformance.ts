import { describe, expect, setSystemTime, test } from "bun:test";
import type { TopicChange } from "../native/session-news";
import { decideDelivery, effectTime, type HandledIdentity } from "./identity";
import { createDeliveryCoordinator, createStoreHold } from "./record-delivery";
import {
  type Binding,
  type ConfirmedHostRecords,
  type ConfirmedOutcome,
  type DurableEffect,
  type HostRead,
  type HostRecord,
  hostRecord,
  projectRecords,
  type RowReference,
} from "./records";
import { T0 } from "./records-test-fixtures";
import { HELD_SUMMARY, REPEAT_CASES } from "./repeat-cases";
import { savedFollows } from "./saved-follows";
import type { SessionGiven, SessionItem, SessionNews } from "./session-mail";
import {
  type HostMessage,
  NeverShownError,
  type OpenSessionMail,
  openSessionMailHost,
  type SessionMailHarness,
} from "./session-mail-host";
import { gap, personsMessage } from "./session-mail-host-test-fixtures";
import { FOLLOWS_GONE, refusedWords, takenOnWords } from "./session-mail-words";
import { createSessionOutage } from "./session-outage";

export type RecordsConformanceHarness = {
  readonly binding: Binding;
  open(): Promise<ConfirmedHostRecords> | ConfirmedHostRecords;
  show(identity: HandledIdentity, saved: boolean): Promise<{ readonly row: RowReference }>;
  saveRows(): Promise<void>;
  hideRows(): Promise<void>;
  loseRecords(): Promise<void>;
  activeSlice(): Promise<ConfirmedHostRecords> | ConfirmedHostRecords;
  outage(operation: "read" | "findRow" | "confirmRow" | "append" | undefined): void | Promise<void>;
  injectRaw(line: string): Promise<void>;
  rebind(): Promise<void>;
  close(): Promise<void>;
};
export type EntryRecordsConformanceHarness = RecordsConformanceHarness & {
  copyRecords(records: readonly HostRecord[]): Promise<void>;
};
export type FileRecordsConformanceHarness = RecordsConformanceHarness & {
  appendTornTail(fragment: string): Promise<void>;
  killMutationOwner(fragment: string): Promise<void>;
};
export type RecordsConformanceFactory =
  | {
      readonly name: string;
      readonly implementation: "deterministic-test-store" | "real-adapter";
      readonly family: "entries";
      create(): Promise<EntryRecordsConformanceHarness>;
    }
  | {
      readonly name: string;
      readonly implementation: "real-adapter";
      readonly family: "files";
      create(): Promise<FileRecordsConformanceHarness>;
    };
export const RECORDS_CONFORMANCE_CASES = [
  "lookup tri-state",
  "own line and repeat",
  "outage pending",
  "unconfirmed append",
  "exact row confirmation",
  "binding invalidation",
  "whole history after compaction",
  "whole history active slice control",
  "batch metadata reopen",
  "unknown optional preservation",
  "complete corruption",
  "mandatory unsupported",
  "admission ordering",
  "native news across a restart",
  "native news whole or not at all",
  "a removal that ends its follow and leaves the saved list",
  "a removal while a follow without the mark waits",
  "follows that are gone",
  "follows that are gone, beside one that waits",
  "the whole list of a session that the program left",
  "a topic that another program ended while a follow of it waits",
  "removals that name a topic twice, or one of another program",
  "a removal that waits while the store saves a whole list",
  "an old topic that the answer to a move takes off, and one that it refuses",
  "a topic that is taken on again while its removal is saved",
  "a topic that another program changes while an answer is saved",
  "the library's own follow out of an answer",
  "an end beside the library's own follow",
  "a host that ends beside a handled, a refused and an open message",
  "a host that ends inside a hand-over",
  "mail to another session's own address",
  "a loss that is named again, also after a restart",
  "a message that was put off before its list was lost",
  "records that a fork copied",
  "torn tail predecessors",
  "two appenders",
  "killed mutation owner",
  "torn native news",
] as const;
export type RecordsConformanceCoverage = {
  readonly name: string;
  readonly implementation: RecordsConformanceFactory["implementation"];
  readonly cases: readonly string[];
};

function value<T>(read: HostRead<T>): T {
  if (read.kind !== "found") throw new Error(`Expected found, got ${read.kind}`);
  return read.value;
}

type Shows<Item> = (item: Item) => Promise<DurableEffect>;

const showsNothing = () => new Promise<never>(() => undefined);

async function startMailHost(
  harness: RecordsConformanceHarness,
  {
    show = showsNothing,
    note = showsNothing,
    takesBack = "seen",
  }: {
    readonly show?: Shows<HostMessage>;
    readonly note?: Shows<{ readonly identity: HandledIdentity; readonly text: string }>;
    readonly takesBack?: "seen" | "taken";
  } = {}
) {
  const records = await harness.open();
  const never = new Promise<never>(() => undefined);
  const reached = Promise.withResolvers<void>();
  let stop: "before" | "after" | undefined;
  let held: { readonly reached: () => void; readonly free: Promise<void> } | undefined;
  const clock = { now: Date.now, setTimer: () => () => undefined };
  const mail = await openSessionMailHost({
    binding: harness.binding,
    records: {
      ...records,
      async append(binding, batch) {
        if (held !== undefined) {
          held.reached();
          await held.free;
        }
        if (stop === undefined) return records.append(binding, batch);
        if (stop === "after") await records.append(binding, batch);
        reached.resolve();
        return never;
      },
    },
    harness: {
      note: (line: Parameters<typeof note>[0]) => ({
        admitted: Promise.resolve(),
        effect: note(line),
        takeBack: async () => "seen",
      }),
      show: (message: HostMessage) => ({
        admitted: Promise.resolve(),
        effect: show(message),
        takeBack: async () => takesBack,
      }),
      isCommand: () => false,
      accept: async () => ({ kind: "card" }),
      mayHaveSeen: async () => false,
      stillHandling: () => undefined,
      wasRead: async () => true,
    } as unknown as SessionMailHarness,
    hold: createStoreHold({
      awaitRetry: async (reason) => {
        throw new Error(reason);
      },
    }),
    outage: createSessionOutage({
      clock,
      note: async () => true,
      save: async () => true,
      told: new Set(),
    }),
    claimRole: () => undefined,
    roleAnswered: () => undefined,
    mailTimes: () => undefined,
    takes: () => [],
    note: async () => true,
    clock,
    clockOffset: () => undefined,
    log: () => undefined,
    opening: new AbortController().signal,
    recordOf: async () => undefined,
    startsFirst: false,
    record: "kept",
  });
  return {
    ...mail,
    give(item: SessionItem): Promise<unknown> {
      const { promise, resolve } = Promise.withResolvers<unknown>();
      void mail.host.give({ ...item, answer: resolve } as SessionGiven);
      return promise;
    },
    holdAppends() {
      const appended = Promise.withResolvers<void>();
      const { promise: free, resolve } = Promise.withResolvers<void>();
      held = { reached: appended.resolve, free };
      return {
        appended: appended.promise,
        release() {
          held = undefined;
          resolve();
        },
      };
    },
    async stopInSave(when: "before" | "after", news: SessionNews) {
      stop = when;
      const saved = mail.host.save(news);
      saved.catch(() => undefined);
      const first = await Promise.race([
        saved.then(() => "saved"),
        reached.promise.then(() => "stopped"),
      ]);
      void mail.close();
      expect(first).toBe("stopped");
    },
  };
}

export function recordsConformance(factory: RecordsConformanceFactory): RecordsConformanceCoverage {
  const reached: string[] = [];
  const register = (name: string, run: (harness: RecordsConformanceHarness) => Promise<void>) => {
    reached.push(name);
    test(name, async () => {
      const harness = await factory.create();
      try {
        await run(harness);
      } finally {
        await harness.close();
      }
    });
  };
  const identity = (binding: Binding): HandledIdentity => ({
    sessionId: binding.sessionId,
    source: "dispatch",
    eventId: "conformance-event",
    dedupeKey: "dispatch:comment:conformance",
    person: {
      resource: "comment",
      id: "019c0000-0000-7000-8000-000000000002",
      target: `session:${binding.sessionId}`,
      mode: "aside",
      attempt: 1,
      edited_at: "2026-12-27T11:59:00Z",
    },
  });
  const record = (binding: Binding, id: string): HostRecord => ({
    format: 1,
    required: true,
    ...binding,
    id,
    recordedAt: 1,
    kind: "completion",
    payload: {
      identity: identity(binding),
      confirmation: "confirmed",
      outcome: { kind: "passed-over", shown: false, reason: "late" },
    },
  });
  describe(`records conformance: ${factory.name} (${factory.implementation})`, () => {
    register("lookup tri-state", async (harness) => {
      const records = await harness.open();
      const incoming = identity(harness.binding);
      expect(await records.findRow(harness.binding, incoming)).toEqual({ kind: "absent" });
      await harness.outage("findRow");
      expect((await records.findRow(harness.binding, incoming)).kind).toBe("unavailable");
      await harness.outage(undefined);
      const effect = await harness.show(incoming, true);
      expect(value(await records.findRow(harness.binding, incoming))).toEqual(effect.row);
    });
    register("own line and repeat", async (harness) => {
      const { binding } = harness;
      const { person, ...post } = identity(binding);
      if (person === undefined) throw new Error("Expected a person's post");
      const attempt = (number: number): HandledIdentity => ({
        ...post,
        eventId: `conformance-attempt-${number}`,
        person: { ...person, attempt: number },
      });
      const stopped: HostRecord<"completion"> = {
        format: 1,
        required: true,
        ...binding,
        id: "stopped",
        recordedAt: 1,
        kind: "completion",
        payload: {
          identity: attempt(1),
          confirmation: "confirmed",
          outcome: {
            kind: "stop-not-known",
            shown: false,
            answer: {
              kind: "dispatch-answer",
              resource: person.resource,
              id: person.id,
              attempt: 1,
              confirmedAt: 1,
            },
          },
        },
      };
      expect((await (await harness.open()).append(binding, [stopped])).kind).toBe("committed");
      const { row } = await harness.show(attempt(2), true);
      const records = await harness.open();
      const seenAt = effectTime(value(await records.confirmRow(binding, row)));
      expect(await records.findRow(binding, attempt(1))).toEqual({ kind: "absent" });
      expect(value(await records.findRepeat(binding, attempt(3), seenAt + 71 * HOUR))).toEqual(row);
      expect(await records.findRepeat(binding, attempt(3), seenAt + 73 * HOUR)).toEqual({
        kind: "absent",
      });
    });
    register("outage pending", async (harness) => {
      await harness.outage("read");
      const held = Promise.withResolvers<void>();
      const release = Promise.withResolvers<void>();
      let effects = 0;
      let settled = false;
      const coordinator = createDeliveryCoordinator({
        records: await harness.open(),
        awaitRetry: async () => {
          held.resolve();
          await release.promise;
        },
      });
      const work = coordinator.deliver({
        binding: harness.binding,
        identity: identity(harness.binding),
        effect: () => {
          effects += 1;
          return {
            admitted: Promise.resolve(),
            effect: Promise.resolve({ kind: "passed-over", shown: false, reason: "late" } as const),
          };
        },
      });
      void work.effect.then(() => {
        settled = true;
      });
      await held.promise;
      expect(effects).toBe(0);
      expect(settled).toBe(false);
      await harness.outage(undefined);
      release.resolve();
      await work.effect;
      expect(effects).toBe(1);
    });
    register("unconfirmed append", async (harness) => {
      const records = await harness.open();
      await harness.outage("append");
      expect(
        (await records.append(harness.binding, [record(harness.binding, "uncommitted")])).kind
      ).toBe("unavailable");
      await harness.outage(undefined);
      const read = await (await harness.open()).read(harness.binding);
      expect(
        read.kind === "absent" || (read.kind === "found" && read.value.completions.length === 0)
      ).toBe(true);
    });
    register("exact row confirmation", async (harness) => {
      const records = await harness.open();
      const effect = await harness.show(identity(harness.binding), false);
      expect((await records.confirmRow(harness.binding, effect.row)).kind).toBe("unavailable");
      await harness.saveRows();
      expect(value(await records.confirmRow(harness.binding, effect.row)).row).toEqual(effect.row);
      const wrong = {
        ...effect.row,
        journal: { ...effect.row.journal, incarnation: "not-this-incarnation" },
      };
      expect((await records.confirmRow(harness.binding, wrong)).kind).not.toBe("found");
    });
    register("binding invalidation", async (harness) => {
      const records = await harness.open();
      await harness.rebind();
      expect((await records.read(harness.binding)).kind).toBe("unavailable");
      expect((await records.findRow(harness.binding, identity(harness.binding))).kind).toBe(
        "unavailable"
      );
    });
    for (const activeOnly of [false, true])
      register(
        activeOnly ? "whole history active slice control" : "whole history after compaction",
        async (harness) => {
          const incoming = identity(harness.binding);
          await harness.show(incoming, true);
          await harness.hideRows();
          await harness.loseRecords();
          let effects = 0;
          const coordinator = createDeliveryCoordinator({
            records: activeOnly ? await harness.activeSlice() : await harness.open(),
          });
          const work = coordinator.deliver({
            binding: harness.binding,
            identity: incoming,
            effect: () => {
              effects += 1;
              return {
                admitted: Promise.resolve(),
                effect: Promise.resolve({
                  kind: "passed-over",
                  shown: false,
                  reason: "control repeat",
                } as const),
              };
            },
          });
          await work.effect;
          expect(effects).toBe(activeOnly ? 1 : 0);
        }
      );
    register("batch metadata reopen", async (harness) => {
      const records = await harness.open();
      expect(
        (
          await records.append(harness.binding, [
            record(harness.binding, "one"),
            record(harness.binding, "two"),
          ])
        ).kind
      ).toBe("committed");
      const view = value(await (await harness.open()).read(harness.binding));
      expect(view.completions).toHaveLength(2);
      expect(view.completions[0]?.identity.person).toEqual({
        resource: "comment",
        id: "019c0000-0000-7000-8000-000000000002",
        target: `session:${harness.binding.sessionId}`,
        mode: "aside",
        attempt: 1,
        edited_at: "2026-12-27T11:59:00Z",
      });
    });
    register("unknown optional preservation", async (harness) => {
      const raw = ` ${JSON.stringify({ ...record(harness.binding, "unknown"), kind: "future-optional", required: false })} \n`;
      await harness.injectRaw(raw);
      const records = await harness.open();
      const before = value(await records.read(harness.binding));
      expect(before.records.map((entry) => entry.raw)).toContain(raw);
      const saved = await records.append(harness.binding, [
        record(harness.binding, "after-unknown"),
      ]);
      expect(saved.kind).toBe("committed");
      const after = value(await (await harness.open()).read(harness.binding));
      expect(after.records.map((entry) => entry.raw)).toContain(raw);
      expect(after.completions).toHaveLength(1);
    });
    register("complete corruption", async (harness) => {
      await harness.injectRaw("{complete invalid json}\n");
      expect((await (await harness.open()).read(harness.binding)).kind).toBe("unavailable");
      expect(
        (
          await (
            await harness.open()
          ).append(harness.binding, [record(harness.binding, "after-bad")])
        ).kind
      ).toBe("unavailable");
    });
    register("mandatory unsupported", async (harness) => {
      await harness.injectRaw(
        `${JSON.stringify({ ...record(harness.binding, "required"), format: 99 })}\n`
      );
      expect((await (await harness.open()).read(harness.binding)).kind).toBe("unavailable");
    });
    register("admission ordering", async (harness) => {
      const firstAdmitted = Promise.withResolvers<void>();
      const firstEffect = Promise.withResolvers<ConfirmedOutcome>();
      const records = await harness.open();
      const coordinator = createDeliveryCoordinator({ records });
      const incoming = identity(harness.binding);
      const waiting: HandledIdentity = {
        sessionId: harness.binding.sessionId,
        source: "dispatch",
        eventId: "second-event",
      };
      const passedOver = (reason: string) => ({
        admitted: Promise.resolve(),
        effect: Promise.resolve({ kind: "passed-over", shown: false, reason } as const),
      });
      const order: number[] = [];
      const first = coordinator.deliver({
        binding: harness.binding,
        identity: incoming,
        effect: () => {
          order.push(1);
          return { admitted: firstAdmitted.promise, effect: firstEffect.promise };
        },
      });
      const second = coordinator.deliver({
        binding: harness.binding,
        identity: waiting,
        effect: () => {
          order.push(2);
          return passedOver("second");
        },
      });
      const passing = createDeliveryCoordinator({ records }).deliver({
        binding: harness.binding,
        identity: { ...waiting, eventId: "passing-event" },
        effect: () => passedOver("passing"),
      });
      await passing.effect;
      expect(order).toEqual([1]);
      firstAdmitted.resolve();
      await second.admitted;
      expect(order).toEqual([1, 2]);
      firstEffect.resolve({ kind: "passed-over", shown: false, reason: "first" });
      await Promise.all([first.effect, second.effect]);
    });
    const numbered = {
      topics: ["notifications.team.deploys"],
      at: { logId: "log-a", listSeq: "9007199254740993", write: "write-a" },
    };
    const follow = (id: string, topic: string) => ({ id, topic, kind: "follow" as const });
    const followedBefore = (id: string, topic: string) => ({
      ...follow(id, topic),
      wasFollowed: true as const,
    });
    const follows = { operation: "replace", topics: numbered.topics } as const;
    const older = {
      session: "older",
      path: "native",
      connectedAt: 1,
      lastHandledStoredAt: 4,
      oldestOpenStoredAt: 2,
      listConfirmedAt: 3,
    } as const;
    register("native news across a restart", async (harness) => {
      const { binding } = harness;
      const ended = { id: "ended", topic: "notifications.team.deploys", kind: "unfollow" } as const;
      const wanted = ["notifications.team.z", "notifications.team.a"];
      const waiting = followedBefore("z", "notifications.team.z");
      const again = follow("b", "notifications.team.a");
      const asked = hostRecord(
        binding,
        "native-session",
        {
          wholeList: "asked",
          changes: [waiting, follow("a", "notifications.team.a"), ended],
          replaces: [older],
          connectedAt: 3,
          connectedAtEnvoy: 2,
        },
        T0,
        "asked"
      );
      const answered = hostRecord(
        binding,
        "follow-change",
        {
          operation: "replace",
          topics: wanted,
          unfollowed: numbered.topics,
          native: {
            changes: [again],
            answered: ["a"],
            list: numbered,
            pathChangeSaved: "move-7_a.b",
            replaced: [{ session: "older", answer: "later" }],
            projectRecord: "a value that only the library reads",
            notices: [
              { id: "lost:INFRA:4", text: "This session can no longer see project INFRA." },
            ],
            repeats: ["message-a"],
          },
        },
        T0,
        "answered"
      );
      const { row } = await harness.show(identity(binding), true);
      const effect = value(await (await harness.open()).confirmRow(binding, row));
      const gap = (gapId: string) =>
        hostRecord(binding, "gap", { gapId, effect, detail: "a loss" }, T0, gapId);
      for (const news of [asked, answered, gap("first"), gap("second")])
        expect((await (await harness.open()).append(binding, [news])).kind).toBe("committed");
      const view = value(await (await harness.open()).read(binding));
      expect(savedFollows(view).state).toEqual({ topics: wanted, unfollowed: numbered.topics });
      const { native } = view;
      expect([...native.changes.values()]).toEqual([waiting, ended, again]);
      expect(native.list).toEqual(numbered);
      expect(native).toMatchObject({
        wholeListAsked: true,
        pathChangeSaved: "move-7_a.b",
        connectedAt: 3,
        connectedAtEnvoy: 2,
        projectRecord: "a value that only the library reads",
        replaced: [{ ...older, answer: { answer: "later" } }],
      });
      expect([...native.notices.keys()]).toEqual(["lost:INFRA:4"]);
      expect(native.messageIds).toEqual(new Set(["message-a"]));
      const over = hostRecord(binding, "native-session", { wholeList: "over" }, T0, "over");
      expect((await (await harness.open()).append(binding, [over])).kind).toBe("committed");
      const later = value(await (await harness.open()).read(binding));
      expect(later.native.wholeListAsked).toBe(false);
    });
    register("native news whole or not at all", async (harness) => {
      const { binding } = harness;
      const saved = hostRecord(binding, "native-session", { list: numbered }, T0, "saved");
      expect((await (await harness.open()).append(binding, [saved])).kind).toBe("committed");
      const half = {
        ...hostRecord(binding, "follow-change", follows, T0, "half"),
        payload: {
          ...follows,
          native: {
            changes: [follow("a", "notifications.team.a")],
            list: { topics: [], at: { logId: "log-b" } },
          },
        },
      } as unknown as HostRecord;
      expect((await (await harness.open()).append(binding, [half])).kind).toBe("unavailable");
      const view = value(await (await harness.open()).read(binding));
      expect(savedFollows(view).state).toBeUndefined();
      const { native } = view;
      expect(native.list).toEqual(numbered);
      expect(native.changes.size).toBe(0);
    });
    const kept = "notifications.team.kept";
    const noNews = { answered: [], refused: [], takenOff: [], takenOn: [] };
    const listOf = (...topics: readonly string[]): SessionNews => ({
      ...noNews,
      list: { topics, leavesOut: [], at: { logId: "log-a", listSeq: 5n, write: "write-a" } },
    });
    const topicsOf = (changes: Iterable<{ readonly topic: string }>) =>
      [...changes].map(({ topic }) => topic);
    const savedOn = async (harness: RecordsConformanceHarness, about: string) => {
      const view = value(await (await harness.open()).read(harness.binding));
      const words = [...view.native.notices.values()].map(({ text }) => text);
      return {
        waiting: topicsOf(view.native.changes.values()),
        follows: savedFollows(view).state?.topics,
        list: view.native.list,
        lines: words.filter((text) => text.includes(about)),
      };
    };
    const savedListOf = (...topics: readonly string[]) => ({
      topics,
      leavesOut: [],
      at: { logId: "log-a", listSeq: "5", write: "write-a" },
    });
    register("a removal that ends its follow and leaves the saved list", async (harness) => {
      for (const when of ["before", "after"] as const) {
        const topic = `notifications.team.stopped-${when}`;
        const removal = { topic, reason: "no_right" };
        const removed = { ...noNews, takenOff: [removal] };
        const first = await startMailHost(harness);
        await first.host.save(listOf(kept, topic));
        await first.host.wholeList();
        await first.stopInSave(when, removed);

        const second = await startMailHost(harness);
        const stood = when === "before" ? [kept, topic] : [kept];
        expect(topicsOf(second.options.changes)).toEqual(stood);
        expect(second.options.savedList?.topics).toEqual(stood);
        await second.host.save(removed);
        const given = await second.host.wholeList();
        expect(given === "not-known" ? given : topicsOf(given)).toEqual([kept]);
        await second.close();
        expect(await savedOn(harness, topic)).toEqual({
          waiting: [kept],
          follows: [kept],
          list: savedListOf(kept),
          lines: (when === "before" ? [removal] : [removal, removal]).map(refusedWords),
        });
      }
      const topic = "notifications.team.ended-elsewhere";
      const third = await startMailHost(harness);
      await third.host.save(listOf(kept, topic));
      await third.host.wholeList();
      const reason = "changed_elsewhere";
      await third.host.save({ ...noNews, takenOff: [{ topic, reason }] });
      await third.close();
      expect(await savedOn(harness, topic)).toMatchObject({
        waiting: [kept, topic],
        follows: [kept, topic],
        list: savedListOf(kept, topic),
      });
    });
    register("a removal while a follow without the mark waits", async (harness) => {
      for (const end of ["refused", "stored"] as const) {
        const topic = `notifications.team.${end}`;
        const removal = { topic, reason: "no_right" };
        const first = await startMailHost(harness);
        await first.host.save(listOf(kept, topic));
        let made: readonly TopicChange[] = [];
        const wishes = (["unfollow", "follow"] as const).map((kind) => ({ topic, kind }));
        await first.change(wishes, (changes) => {
          made = changes;
        });
        await first.host.save({ ...noNews, takenOff: [removal] });
        await first.close();
        expect(await savedOn(harness, topic)).toEqual({
          waiting: [topic, topic],
          follows: [kept, topic],
          list: savedListOf(kept),
          lines: [],
        });

        const second = await startMailHost(harness);
        expect(second.options.changes).toEqual(made);
        await second.host.save({
          ...listOf(kept, ...(end === "stored" ? [topic] : [])),
          answered: made.map(({ id }) => id),
          refused: end === "refused" ? [removal] : [],
        });
        await second.close();
        expect(await savedOn(harness, topic)).toEqual(
          end === "refused"
            ? {
                waiting: [],
                follows: [kept],
                list: savedListOf(kept),
                lines: [refusedWords(removal)],
              }
            : {
                waiting: [],
                follows: [kept, topic],
                list: savedListOf(kept, topic),
                lines: [],
              }
        );
      }
    });
    for (const [name, wished] of [
      ["follows that are gone", []],
      ["follows that are gone, beside one that waits", ["notifications.team.wished"]],
    ] as const)
      register(name, async (harness) => {
        const { binding } = harness;
        const leavesOut = [{ topic: kept, what: ["private_projects"] }];
        const listed = hostRecord(
          binding,
          "native-session",
          {
            list: { ...savedListOf(kept, "notifications.team.lost"), leavesOut },
          },
          T0,
          "listed"
        );
        expect((await (await harness.open()).append(binding, [listed])).kind).toBe("committed");
        const first = await startMailHost(harness);
        let made: readonly TopicChange[] = [];
        const wishes = wished.map((topic) => ({ topic, kind: "follow" as const }));
        await first.change(wishes, (changes) => {
          made = changes;
        });
        expect(await first.host.wholeList()).toBe("not-known");
        await first.host.save({ ...noNews, followsGone: true });
        await first.close();

        const second = await startMailHost(harness);
        expect(second.options.savedList).toEqual({
          topics: [],
          at: { logId: "log-a", listSeq: 5n, write: "write-a" },
        });
        expect(second.options.changes).toEqual(made);
        expect(await second.host.wholeList()).toEqual(made);
        await second.close();
        expect(await savedOn(harness, FOLLOWS_GONE)).toEqual({
          waiting: [...wished],
          follows: [...wished],
          list: savedListOf(),
          lines: [FOLLOWS_GONE],
        });
      });
    register("the whole list of a session that the program left", async (harness) => {
      const mail = await startMailHost(harness);
      await mail.host.save(listOf(kept));
      await harness.rebind();
      const asked = mail.host.wholeList();
      if (factory.family === "entries") await expect(asked).rejects.toThrow();
      else {
        const given = await asked;
        expect(given === "not-known" ? given : topicsOf(given)).toEqual([kept]);
      }
      await mail.close();
    });
    const elsewhere = (topic: string) => ({ topic, reason: "changed_elsewhere" as const });
    const changeOf = async (mail: OpenSessionMail, topic: string, kind: TopicChange["kind"]) => {
      let made: readonly TopicChange[] = [];
      await mail.change([{ topic, kind }], (changes) => {
        made = changes;
      });
      return made;
    };
    register("a topic that another program ended while a follow of it waits", async (harness) => {
      for (const when of ["before", "after"] as const) {
        const topic = `notifications.team.off-${when}`;
        const changed = { ...listOf(kept), takenOff: [elsewhere(topic)] };
        const first = await startMailHost(harness);
        await first.host.save(listOf(kept, topic));
        const made = await changeOf(first, topic, "follow");
        await first.stopInSave(when, changed);

        const second = await startMailHost(harness);
        expect(second.options.changes).toEqual(made);
        if (when === "before") await second.host.save(changed);
        expect(await savedOn(harness, topic)).toEqual({
          waiting: [topic],
          follows: [kept, topic],
          list: savedListOf(kept),
          lines: [refusedWords(elsewhere(topic))],
        });
        await second.host.save({ ...listOf(kept, topic), answered: made.map(({ id }) => id) });
        await second.close();
      }
    });
    register("removals that name a topic twice, or one of another program", async (harness) => {
      const removalOf = (topic: string) => ({ topic, reason: "no_right" });
      const twice = "notifications.team.twice";
      const unknown = "notifications.team.unknown";
      const mail = await startMailHost(harness);
      await mail.host.save(listOf(kept, twice));
      const [given] = await Promise.all([
        mail.host.wholeList(),
        mail.host.save({ ...noNews, takenOff: [removalOf(twice)] }),
        mail.host.save({ ...noNews, takenOff: [removalOf(twice), removalOf(unknown)] }),
      ]);
      expect(given === "not-known" ? given : topicsOf(given)).toEqual([kept, twice]);
      await mail.close();
      expect(await savedOn(harness, "notifications.team.")).toEqual({
        waiting: [kept],
        follows: [kept],
        list: savedListOf(kept),
        lines: [twice, twice, unknown].map((topic) => refusedWords(removalOf(topic))),
      });
    });
    register("a removal that waits while the store saves a whole list", async (harness) => {
      const topic = "notifications.team.late";
      const removal = { topic, reason: "no_right" };
      const first = await startMailHost(harness);
      await first.host.save(listOf(kept, topic));
      const { appended, release } = first.holdAppends();
      const answers: string[] = [];
      const asked = first.host.wholeList().finally(() => answers.push("whole list"));
      const removed = first.host
        .save({ ...noNews, takenOff: [removal] })
        .finally(() => answers.push("removal"));
      await appended;
      expect(answers).toEqual([]);
      release();
      const [given] = await Promise.all([asked, removed]);
      expect(answers).toEqual(["whole list", "removal"]);
      expect(given === "not-known" ? given : topicsOf(given)).toEqual([kept, topic]);
      await first.close();
      const second = await startMailHost(harness);
      expect(topicsOf(second.options.changes)).toEqual([kept]);
      await second.close();
      expect(await savedOn(harness, topic)).toEqual({
        waiting: [kept],
        follows: [kept],
        list: savedListOf(kept),
        lines: [refusedWords(removal)],
      });
    });
    register(
      "an old topic that the answer to a move takes off, and one that it refuses",
      async (harness) => {
        for (const when of ["before", "after"] as const) {
          const off = { topic: `notifications.team.off-${when}`, reason: "no_right" };
          const refused = { topic: `notifications.team.no-${when}`, reason: "not_taken_over" };
          const answer: SessionNews = {
            ...listOf(kept),
            pathChangeSaved: `move-${when}`,
            takenOff: [off],
            refused: [refused],
          };
          const first = await startMailHost(harness);
          await first.host.save(listOf(kept));
          await first.stopInSave(when, answer);
          const second = await startMailHost(harness);
          if (when === "before") await second.host.save(answer);
          await second.host.save({ ...listOf(kept), refused: [refused] });
          await second.close();
          const { lines, ...saved } = await savedOn(harness, `-${when}`);
          expect(saved).toEqual({ waiting: [], follows: [kept], list: savedListOf(kept) });
          expect(lines).toEqual([refused, off].map(refusedWords));
        }
      }
    );

    register("a topic that is taken on again while its removal is saved", async (harness) => {
      const topic = "notifications.team.back";
      const removal = { topic, reason: "no_right" };
      const mail = await startMailHost(harness);
      await mail.host.save(listOf(kept, topic));
      const [made] = await Promise.all([
        changeOf(mail, topic, "follow"),
        mail.host.save({ ...noNews, takenOff: [removal] }),
        mail.host.save({ ...listOf(kept, topic), takenOn: [elsewhere(topic)] }),
      ]);
      await mail.close();
      expect(made).toMatchObject([{ topic, wasFollowed: true }]);
      expect(await savedOn(harness, topic)).toEqual({
        waiting: [],
        follows: [kept, topic],
        list: savedListOf(kept, topic),
        lines: [refusedWords(removal), takenOnWords(topic)],
      });
    });
    register("a topic that another program changes while an answer is saved", async (harness) => {
      for (const kind of ["follow", "unfollow"] as const) {
        const topic = `notifications.team.${kind}`;
        const isFollow = kind === "follow";
        const later = isFollow ? [kept] : [kept, topic];
        const mail = await startMailHost(harness);
        await mail.host.save(listOf(...later));
        const answered = (await changeOf(mail, topic, kind)).map(({ id }) => id);
        await Promise.all([
          mail.host.save({ ...listOf(...(isFollow ? [kept, topic] : [kept])), answered }),
          mail.host.save({
            ...listOf(...later),
            ...(isFollow ? { takenOff: [elsewhere(topic)] } : { takenOn: [elsewhere(topic)] }),
          }),
        ]);
        await mail.close();
        expect(await savedOn(harness, topic)).toEqual({
          waiting: [],
          follows: later,
          list: savedListOf(...later),
          lines: [isFollow ? refusedWords(elsewhere(topic)) : takenOnWords(topic)],
        });
      }
    });
    register("the library's own follow out of an answer", async (harness) => {
      for (const when of ["before", "after"] as const) {
        const topic = `notifications.team.made-${when}`;
        const made = follow(`made-${when}`, topic);
        const answer = { ...listOf(kept), changes: [made] };
        const first = await startMailHost(harness);
        await first.host.save(listOf(kept, topic));
        await first.stopInSave(when, answer);

        const second = await startMailHost(harness);
        expect(second.options.changes).toEqual(when === "before" ? [] : [made]);
        expect(second.options.savedList?.topics).toEqual(
          when === "before" ? [kept, topic] : [kept]
        );
        await second.host.save(answer);
        await second.close();

        const third = await startMailHost(harness);
        expect(third.options.changes).toEqual([made]);
        expect(await savedOn(harness, topic)).toEqual({
          waiting: [topic],
          follows: [kept, topic],
          list: savedListOf(kept),
          lines: [],
        });
        await third.host.save({ ...listOf(kept, topic), answered: [made.id] });
        await third.close();
        expect(await savedOn(harness, topic)).toEqual({
          waiting: [],
          follows: [kept, topic],
          list: savedListOf(kept, topic),
          lines: [],
        });
      }
    });
    register("an end beside the library's own follow", async (harness) => {
      for (const order of ["before", "after"] as const) {
        const topic = `notifications.team.ended-${order}`;
        const made = follow(`ended-${order}`, topic);
        const first = await startMailHost(harness);
        await first.host.save(listOf(kept, topic));
        const answer = { ...listOf(kept), changes: [made] };
        const early = order === "before" ? changeOf(first, topic, "unfollow") : undefined;
        const saved = first.host.save(answer);
        const ended = await (early ?? changeOf(first, topic, "unfollow"));
        await saved;
        await first.close();
        expect(await savedOn(harness, topic)).toEqual({
          waiting: [topic, topic],
          follows: [kept],
          list: savedListOf(kept),
          lines: [],
        });

        const second = await startMailHost(harness);
        expect(second.options.changes).toEqual([made, ...ended]);
        await second.host.save({ ...listOf(kept, topic), answered: [made.id] });
        expect(await savedOn(harness, topic)).toEqual({
          waiting: [topic],
          follows: [kept],
          list: savedListOf(kept, topic),
          lines: [],
        });
        await second.host.save({ ...listOf(kept), answered: ended.map(({ id }) => id) });
        await second.close();
        expect(await savedOn(harness, topic)).toEqual({
          waiting: [],
          follows: [kept],
          list: savedListOf(kept),
          lines: [],
        });
      }
    });
    const messageTo = ({ binding }: RecordsConformanceHarness, name: string, post: string) =>
      personsMessage(name, name, {}, { post, to: binding.sessionId });
    const rowOf = async (
      harness: RecordsConformanceHarness,
      { identity }: { readonly identity: HandledIdentity }
    ) => {
      const { row } = await harness.show(identity, true);
      return value(await (await harness.open()).confirmRow(harness.binding, row));
    };
    register(
      "a host that ends beside a handled, a refused and an open message",
      async (harness) => {
        const shown = messageTo(harness, "shown", "019c0000-0000-7000-8000-000000000011");
        const refused = messageTo(harness, "refused", "019c0000-0000-7000-8000-000000000012");
        const open = messageTo(harness, "open", "019c0000-0000-7000-8000-000000000013");
        const handedOver: (string | undefined)[] = [];
        const start = async () => {
          const reached = Promise.withResolvers<void>();
          const mail = await startMailHost(harness, {
            async show(message) {
              const name = message.rendered.delivery?.body;
              handedOver.push(name);
              if (name === "shown") return rowOf(harness, message);
              if (name === "refused") throw new NeverShownError("the harness cannot show it");
              reached.resolve();
              return showsNothing();
            },
          });
          return { ...mail, reached: reached.promise };
        };
        const first = await start();
        expect(await first.give(shown)).toBe("handled");
        expect(await first.give(refused)).toBe("never");
        const waiting = first.give(open);
        await first.reached;
        await first.close();
        expect(await waiting).toBe("not-now");

        const second = await start();
        expect(await second.give(shown)).toBe("handled-before");
        expect(await second.give(refused)).toBe("never");
        const again = second.give(open);
        await second.reached;
        await second.close();
        expect(await again).toBe("not-now");
        expect(handedOver).toEqual(["shown", "refused", "open", "open"]);
      }
    );
    register("mail to another session's own address", async (harness) => {
      const { sessionId } = harness.binding;
      const handedOver: (string | undefined)[] = [];
      const mail = await startMailHost(harness, {
        async show(message) {
          handedOver.push(message.rendered.delivery?.body);
          return rowOf(harness, message);
        },
      });
      const words: unknown[] = [];
      for (const [index, { to, address }] of [
        { to: "ses-other", address: "ses-other" },
        { to: "ses-other", address: "ALPHA.ses-other" },
        { to: sessionId, address: `ALPHA.${sessionId}` },
      ].entries()) {
        const name = `message-${index}`;
        const item = { mail: { origin_subject: `notifications.agent.${address}` } };
        const post = `019c0000-0000-7000-8000-00000000002${index}`;
        words.push(await mail.give(personsMessage(name, name, item, { post, to })));
      }
      await mail.close();
      expect(words).toEqual(["not-now", "not-now", "handled"]);
      expect(handedOver).toEqual(["message-2"]);
    });
    register("a host that ends inside a hand-over", async (harness) => {
      const item = messageTo(harness, "last", "019c0000-0000-7000-8000-000000000014");
      const saved = Promise.withResolvers<void>();
      const ending = Promise.withResolvers<() => void>();
      const first = await startMailHost(harness, {
        async show(message) {
          const end = await ending.promise;
          end();
          const effect = await rowOf(harness, message);
          saved.resolve();
          return effect;
        },
      });
      ending.resolve(first.close);
      expect(await first.give(item)).toBe("not-now");
      await saved.promise;
      let handOvers = 0;
      const second = await startMailHost(harness, {
        show(message) {
          handOvers += 1;
          return rowOf(harness, message);
        },
      });
      expect(await second.give(item)).toBe("handled");
      await second.close();
      expect(handOvers).toBe(0);
    });
    register("a loss that is named again, also after a restart", async (harness) => {
      const lines: string[] = [];
      const start = () =>
        startMailHost(harness, {
          note(line) {
            lines.push(line.text);
            return rowOf(harness, { identity: identity(harness.binding) });
          },
        });
      const session = harness.binding.sessionId;
      const loss = gap({ session, last_lost: 7n, since: Date.parse("2026-12-27T12:00:00Z") });
      const first = await start();
      expect(await first.give(loss)).toBe("handled");
      expect(await first.give(loss)).toBe("handled-before");
      await first.close();
      const second = await start();
      expect(await second.give(loss)).toBe("handled-before");
      await second.close();
      expect(lines).toEqual([expect.stringContaining("since 2026-12-27T12:00:00Z may be missing")]);
    });
    register("a message that was put off before its list was lost", async (harness) => {
      const shown: string[] = [];
      const handed = Promise.withResolvers<void>();
      const mail = await startMailHost(harness, {
        takesBack: "taken",
        show(message) {
          shown.push(message.subject);
          handed.resolve();
          return shown.length === 1 ? showsNothing() : rowOf(harness, message);
        },
      });
      await mail.host.save(listOf(kept));
      const item = messageTo(harness, "secret", "019c0000-0000-7000-8000-000000000015");
      const waiting = mail.give(item);
      await handed.promise;
      mail.host.tellSession({ kind: "project-gone", project: item.mail.origin_project });
      expect(await waiting).toBe("not-now");
      await mail.host.save({ ...noNews, listWasAsked: true });
      await mail.host.wholeList();
      await mail.host.save({ ...listOf(kept), listAskIsOver: true });
      expect(shown).toHaveLength(1);
      expect(await mail.give(item)).toBe("handled");
      expect(await mail.give(item)).toBe("handled-before");
      expect(shown).toHaveLength(2);
      await mail.close();
    });
    if (factory.family === "entries") {
      const name = "records that a fork copied";
      reached.push(name);
      test(name, async () => {
        const harness = await factory.create();
        try {
          const { binding } = harness;
          const first = { sessionId: "forked-from", journalId: "journal-of-the-first" };
          await harness.copyRecords([
            hostRecord(
              first,
              "follow-change",
              {
                ...follows,
                native: {
                  changes: [follow("a", "notifications.team.a")],
                  list: numbered,
                  projectRecord: "a value of the first session",
                  notices: [{ id: "word", text: "a word for the first session" }],
                },
              },
              T0,
              "copied-list"
            ),
            hostRecord(first, "native-session", { wholeList: "asked" }, T0, "copied-asked"),
          ]);
          const own = await (await harness.open()).append(binding, [record(binding, "own")]);
          expect(own.kind).toBe("committed");
          const view = value(await (await harness.open()).read(binding));
          expect(view.completions.map(({ id }) => id)).toEqual(["own"]);
          expect(savedFollows(view).state).toBeUndefined();
          expect(view.native).toEqual(value(projectRecords(binding, [])).native);
        } finally {
          await harness.close();
        }
      });
    }
    if (factory.family === "files") {
      const fileCase = (
        name: string,
        run: (harness: FileRecordsConformanceHarness) => Promise<void>
      ) => {
        reached.push(name);
        test(name, async () => {
          const harness = await factory.create();
          try {
            await run(harness);
          } finally {
            await harness.close();
          }
        });
      };
      fileCase("torn tail predecessors", async (harness) => {
        const records = await harness.open();
        await records.append(harness.binding, [
          record(harness.binding, "before-1"),
          record(harness.binding, "before-2"),
        ]);
        await harness.appendTornTail('{"format":1');
        const reopened = await harness.open();
        await reopened.append(harness.binding, [record(harness.binding, "after-tail")]);
        expect(
          value(await reopened.read(harness.binding)).completions.map((entry) => entry.id)
        ).toEqual(["before-1", "before-2", "after-tail"]);
      });
      fileCase("two appenders", async (harness) => {
        const first = await harness.open();
        const second = await harness.open();
        await Promise.all(
          Array.from({ length: 12 }, (_, index) =>
            (index % 2 === 0 ? first : second).append(harness.binding, [
              record(harness.binding, `writer-${index}`),
            ])
          )
        );
        const ids = value(await (await harness.open()).read(harness.binding))
          .completions.map((entry) => entry.id)
          .sort();
        expect(ids).toEqual(Array.from({ length: 12 }, (_, index) => `writer-${index}`).sort());
      });
      fileCase("killed mutation owner", async (harness) => {
        await (await harness.open()).append(harness.binding, [
          record(harness.binding, "before-kill"),
        ]);
        await harness.killMutationOwner('{"format":');
        const recovered = await harness.open();
        await recovered.append(harness.binding, [record(harness.binding, "after-kill")]);
        expect(
          value(await recovered.read(harness.binding)).completions.map((entry) => entry.id)
        ).toEqual(["before-kill", "after-kill"]);
      });
      fileCase("torn native news", async (harness) => {
        const { binding } = harness;
        const saved = hostRecord(
          binding,
          "native-session",
          {
            changes: [follow("a", "notifications.team.a")],
          },
          T0,
          "saved"
        );
        await (await harness.open()).append(binding, [saved]);
        const takenOff = { id: "taken-off", text: "This session no longer follows team.deploys." };
        const torn = JSON.stringify(
          hostRecord(
            binding,
            "follow-change",
            {
              ...follows,
              native: { answered: ["a"], list: numbered, notices: [takenOff] },
            },
            T0,
            "torn"
          )
        );
        await harness.appendTornTail(torn.slice(0, -1));
        const own = await (await harness.open()).append(binding, [record(binding, "after-tail")]);
        expect(own.kind).toBe("committed");
        const view = value(await (await harness.open()).read(binding));
        expect(view.completions.map(({ id }) => id)).toEqual(["after-tail"]);
        expect(savedFollows(view).state).toBeUndefined();
        const { native } = view;
        expect([...native.changes.keys()]).toEqual(["a"]);
        expect(native.list).toBeUndefined();
        expect(native.notices.size).toBe(0);
      });
    }
  });
  return { name: factory.name, implementation: factory.implementation, cases: reached };
}

export function requireRealRecordsConformance(
  coverage: readonly RecordsConformanceCoverage[]
): void {
  const real = coverage.filter((entry) => entry.implementation === "real-adapter");
  for (const name of RECORDS_CONFORMANCE_CASES) {
    if (!real.some((entry) => entry.cases.includes(name)))
      throw new Error(`No real adapter conformance case: ${name}`);
  }
}

export type RepeatLineHarness = {
  readonly binding: Binding;
  leave(identity: HandledIdentity, card: string, at: number): Promise<void>;
  open(): Promise<ConfirmedHostRecords> | ConfirmedHostRecords;
};
export type RepeatLineFactory = {
  readonly name: string;
  readonly line: "card" | "typed";
  create(): Promise<RepeatLineHarness>;
};

const HOUR = 3_600_000;

function printedCard(identity: HandledIdentity): string {
  const head = `envoy:\n  id: ${identity.eventId}\n  from: ${identity.sender ?? identity.source}`;
  return identity.source === "dispatch"
    ? `${head}\n  dispatch:\n    type: issue.updated`
    : `${head}\n  summary: ${identity.source === "agent" ? HELD_SUMMARY : "an event"}`;
}

export function repeatLineConformance(factory: RepeatLineFactory): void {
  const addressed = (identity: HandledIdentity, { sessionId }: Binding): HandledIdentity => {
    const { person } = identity;
    const target =
      person?.target === `session:${identity.sessionId}` ? `session:${sessionId}` : person?.target;
    return {
      ...identity,
      sessionId,
      ...(person === undefined || target === undefined ? {} : { person: { ...person, target } }),
    };
  };
  const leave = async (
    harness: RepeatLineHarness,
    line: HandledIdentity,
    at: number
  ): Promise<void> => {
    setSystemTime(new Date(at - 1));
    try {
      await harness.leave(line, printedCard(line), at);
    } finally {
      setSystemTime();
    }
  };
  const passedOver = { kind: "passed-over", shown: false, reason: "new to the agent" } as const;
  const shows = async (
    records: ConfirmedHostRecords,
    binding: Binding,
    identity: HandledIdentity,
    now: number
  ): Promise<boolean> => {
    let effects = 0;
    await createDeliveryCoordinator({ records, now: () => now }).deliver({
      binding,
      identity,
      effect: () => {
        effects += 1;
        return { admitted: Promise.resolve(), effect: Promise.resolve(passedOver) };
      },
    }).effect;
    return effects > 0;
  };
  describe(`a line without its record: ${factory.name}`, () => {
    for (const { name, held, next, hours, repeats } of REPEAT_CASES) {
      if (factory.line === "typed" && held.person === undefined) continue;
      test(`${name}, ${hours} hours later, is ${repeats ? "a repeat" : "new"}`, async () => {
        const harness = await factory.create();
        const { binding } = harness;
        const line = addressed(held, binding);
        await leave(harness, line, Date.now() - hours * HOUR);
        const records = await harness.open();
        expect(await shows(records, binding, addressed(next, binding), Date.now())).toBe(!repeats);
      });
    }

    test("a record made from a line counts from the time of the line", async () => {
      const harness = await factory.create();
      const { binding } = harness;
      const [retried] = REPEAT_CASES.filter(({ next }) => next.person?.attempt === 2);
      if (retried === undefined) throw new Error("no case holds a Retry");
      const line = addressed(retried.held, binding);
      const at = Date.now() - 48 * HOUR;
      await leave(harness, line, at);
      const records = await harness.open();
      const coordinator = createDeliveryCoordinator({ records });
      await coordinator.deliver({
        binding,
        identity: line,
        effect: () => {
          throw new Error("the line was not found");
        },
      }).effect;
      const view = value(await records.read(binding));
      const retry = addressed(retried.next, binding);
      expect(decideDelivery(view, retry, undefined, at + 71 * HOUR).kind).toBe("handled");
      expect(decideDelivery(view, retry, undefined, at + 73 * HOUR).kind).toBe("unseen");
    });

    test("a line answers for its own message for good, also once a Retry is recorded on it", async () => {
      const harness = await factory.create();
      const { binding } = harness;
      const [retried] = REPEAT_CASES.filter(({ next }) => next.person?.attempt === 2);
      const person = retried?.next.person;
      if (retried === undefined || person === undefined) throw new Error("no case holds a Retry");
      const attempt = (number: number): HandledIdentity =>
        addressed(
          { ...retried.next, eventId: `sent-${number}`, person: { ...person, attempt: number } },
          binding
        );
      const at = Date.now() - 48 * HOUR;
      await leave(harness, addressed(retried.held, binding), at);
      const records = await harness.open();
      expect(await shows(records, binding, attempt(2), at + 71 * HOUR)).toBe(false);
      expect(await shows(records, binding, attempt(1), at + 73 * HOUR)).toBe(false);
      expect(await shows(records, binding, attempt(3), at + 73 * HOUR)).toBe(true);
    });

    test("older words that come after the line of newer ones, and before its record, show once at most", async () => {
      const harness = await factory.create();
      const { binding } = harness;
      const [post] = REPEAT_CASES.flatMap(({ held }) => (held.person === undefined ? [] : [held]));
      if (post?.person === undefined) throw new Error("no case holds a person's post");
      const newer = { ...post, person: { ...post.person, edited_at: "2026-12-27T12:01:00Z" } };
      const older = addressed({ ...post, eventId: "older-words" }, binding);
      const at = Date.now() - HOUR;
      await leave(harness, addressed(newer, binding), at);
      const records = await harness.open();
      await shows(records, binding, older, at + 1);
      expect(await shows(records, binding, older, at + 2)).toBe(false);
    });
  });
}

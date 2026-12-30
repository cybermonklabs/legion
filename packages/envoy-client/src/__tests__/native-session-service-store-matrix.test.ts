import { expect, test } from "bun:test";
import type { SessionListBase } from "@legion/contracts/envoy-native";
import {
  A,
  B,
  bench,
  type Program,
  SESSION,
  TRY_AGAIN,
} from "../../test/native/session-mail/bench";
import type { SessionService } from "../../test/native/session-mail/service";
import type { Moment } from "../../test/native/session-mail/types";

/** @internal A write without a change. Where the log lacks the list in force, that refuses it and the list goes in again. */
const write = (program: Program, base: SessionListBase) => program.list({ start: false, base });

/** @internal Each store goes back to an earlier moment, under its own identity or a new one. The mailboxes always get a new one. */
const COLUMNS = {
  log: ["log"],
  newLog: ["log", "log-2"],
  records: ["records"],
  newRecords: ["records", "records-2"],
  newMailboxes: ["mailboxes", "mailbox-2"],
  fanout: ["fanout"],
  newFanout: ["fanout", "fanout-2"],
} as const satisfies Record<string, readonly [keyof Moment, string?]>;
type Column = keyof typeof COLUMNS;
interface Bench {
  readonly service: SessionService;
  readonly program: Program;
  readonly store: (n: number) => bigint | undefined;
  readonly pass: (ms: number) => Promise<void>;
}
interface Fixture {
  readonly earlier: Moment;
  readonly probe: (counts: boolean) => Promise<void>;
}

const CELLS = {
  "fan-out place": {
    log: [true, "273: the returned log must reach fan-out's place"],
    newLog: [false, "273: another log identity has no old-number wait"],
    records: [true, "273: the records do not own fan-out's place"],
    newRecords: [true, "273,282: records loss leaves the log's floor"],
    newMailboxes: [true, "273: the mailbox place is not this write floor"],
    fanout: [false, "273: the returned fan-out store holds its earlier place"],
    newFanout: [false, "273,370: the earlier place returns with a reported loss"],
  },
  "fan-out row": {
    log: [true, "77,269: at an equal number another write ID shows that the list was passed over"],
    newLog: [false, "77,79: reading the new log establishes its own list row"],
    records: [true, "77,269: returning the copy does not replace fan-out's row"],
    newRecords: [true, "77,282: a records loss does not change the row's write ID"],
    newMailboxes: [true, "77,282: a mailbox loss does not change the row's write ID"],
    fanout: [false, "77: the returned row has not read this list"],
    newFanout: [false, "77,370: a lost row is read again with a reported loss"],
  },
  "list number in the records copy": {
    log: [true, "273: the copy's number still bounds a returned log"],
    newLog: [false, "273: old-log copy numbers do not bound a new log"],
    records: [false, "273: the earlier copy no longer names the later number"],
    newRecords: [false, "273,282: the copy's number is lost, not silently recovered"],
    newMailboxes: [true, "273: a mailbox loss does not erase the copy's number"],
    fanout: [true, "273: the held-back row cannot erase the copy's number"],
    newFanout: [true, "273,370: a fan-out loss does not erase the copy's number"],
  },
  "whole_wanted.above": {
    log: [true, "274,323: returning the log does not end the lost-number floor"],
    newLog: [false, "323: every replaces the old number under another log identity"],
    records: [false, "274,323: the earlier records predate the lost-number request"],
    newRecords: [false, "282,323: lost records report a loss but cannot retain an absent number"],
    newMailboxes: [true, "282,323: cutting mailbox numbers does not end the wanted list"],
    fanout: [true, "274,323: the request outlives the row that first saw no such number"],
    newFanout: [true, "282,323: a new fan-out loss does not end the wanted number"],
  },
  "an untold loss": {
    log: [true, "74,285,358: the unread lost copy still needs a gap"],
    newLog: [true, "282,358: log recovery does not acknowledge the mailbox's lost copy"],
    records: [true, "74,285: earlier records do not acknowledge an untold loss"],
    newRecords: [true, "282,370: the old loss is told beside the records loss"],
    newMailboxes: [false, "282,366: the old copy is gone; mailbox recovery itself is a loss"],
    fanout: [true, "74,285: returning the row does not acknowledge the lost copy"],
    newFanout: [true, "282,370: the old loss is told beside the fan-out loss"],
  },
  "a topic taken off": {
    log: [true, "119,165: the copy retains the removal until the host saves it"],
    newLog: [true, "119,165: writing the list back does not restore an ended topic"],
    records: [true, "163,165: the log retains the removal until the host saves it"],
    newRecords: [true, "163,165,282: a records loss does not acknowledge the removal"],
    newMailboxes: [true, "163,165,282: mailbox recovery does not acknowledge the removal"],
    fanout: [true, "163,165: a row that missed the removal cannot end its notice"],
    newFanout: [true, "163,165,370: a fan-out loss does not acknowledge the removal"],
  },
  "a list that only fan-out's row still names": {
    log: [true, "274: the log lacks the list that the row names"],
    newLog: [false, "77,79: the row names what fan-out reads in the new log"],
    records: [true, "274: the copy lacks the list that the row names"],
    newRecords: [true, "274,282: a loss of the records takes nothing from the row"],
    newMailboxes: [true, "274,282: a loss of the mailboxes takes nothing from the row"],
    fanout: [false, "274: the earlier row names a list that stands"],
    newFanout: [false, "274,370: the lost row is a loss of its own"],
  },
} as const satisfies Record<string, Record<Column, readonly [counts: boolean, calls: string]>>;
type Fact = keyof typeof CELLS;

function floorProbe(
  { service, program }: Bench,
  list_id: string,
  floor: bigint,
  isLost = false
): Fixture["probe"] {
  return async (counts) => {
    const answer = await program.end(list_id);
    if (!counts) {
      expect(answer).toEqual({ status: "ended" });
      expect(service.moment().log.last).toBeLessThan(floor);
      expect(service.moment().log.lists.get(SESSION)).toMatchObject({
        ended: true,
        list: { topics: [] },
      });
      return;
    }
    expect(answer).toEqual(TRY_AGAIN);
    expect(service.moment().log.last).toBe(1n);
    service.growLog(floor);
    if (isLost) expect(await program.end(list_id)).toEqual(TRY_AGAIN);
    expect(await program.end(list_id)).toEqual({ status: "ended" });
    expect(service.moment().log.last).toBeGreaterThan(floor);
  };
}

async function prepare(fact: Fact, b: Bench): Promise<Fixture> {
  const { service, program, store, pass } = b;
  if (fact === "fan-out row") {
    const empty = service.moment();
    service.holdFanout(true);
    await program.signIn([A]);
    const earlier = service.moment();
    service.restore({ log: empty.log, records: empty.records });
    expect(await program.list()).toEqual({ status: "no_list" });
    await program.stored({ whole: true, add: [B] });
    const page = await program.page();
    await program.receipt({ gaps: page.gaps });
    service.holdFanout(false);
    const readWrite = service.moment().fanout.rows.get(SESSION)?.write_id;
    expect(readWrite).toBeDefined();
    expect(readWrite).not.toBe(earlier.log.lists.get(SESSION)?.write_id);
    service.holdFanout(true);
    service.restore({ log: earlier.log, records: earlier.records });
    return {
      earlier,
      probe: async (counts) => {
        const list_seq = counts ? 2n : 1n;
        service.holdFanout(false);
        expect(await program.known()).toMatchObject({ list_seq, list_read: true });
        expect(service.moment().log.last).toBe(list_seq);
        expect(service.moment().fanout.rows.get(SESSION)).toMatchObject({
          write_id: earlier.log.lists.get(SESSION)?.write_id,
          list: { topics: [A] },
        });
        store(7);
        expect(service.moment().mailboxes.entries.get(SESSION)?.at(-1)).toMatchObject({
          type: "copy",
          copy: { list_seq },
        });
      },
    };
  }

  const first = await program.signIn([A, B]);
  const earlier = service.moment();
  if (fact === "a list that only fan-out's row still names") {
    await program.stored({ start: false, base: first, remove: [B] });
    service.restore({ log: earlier.log, records: earlier.records });
    return {
      earlier,
      probe: async (counts) => {
        service.growLog(2n);
        await pass(60_000);
        expect(await program.known()).toMatchObject({ list_seq: 1n, list_read: true });
        expect(service.moment().log.last).toBe(counts ? 3n : 2n);
      },
    };
  }
  if (fact === "fan-out place") {
    service.growLog(9n);
    service.restore({ log: earlier.log });
    return { earlier, probe: floorProbe(b, first.list_id, 9n) };
  }
  if (fact === "list number in the records copy") {
    service.holdFanout(true);
    service.growLog(9n);
    await program.stored({ start: false, base: first, remove: [B] });
    service.restore({ log: earlier.log });
    return { earlier, probe: floorProbe(b, first.list_id, 10n, true) };
  }
  if (fact === "whole_wanted.above") {
    service.holdFanout(true);
    expect(
      await program.list({ base: { log_id: first.log_id, list_seq: 9n, write: "f".repeat(32) } })
    ).toEqual({
      status: "no_list",
    });
    const page = await program.page();
    await program.receipt({ gaps: page.gaps });
    return { earlier, probe: floorProbe(b, first.list_id, 9n) };
  }
  if (fact === "an untold loss") {
    expect(store(1)).toBe(1n);
    service.loseCopy(SESSION, 1n);
    return {
      earlier,
      probe: async (counts) => {
        const page = await program.page();
        expect(page.gaps.some(({ last_lost }) => last_lost === 1n)).toBe(counts);
        await program.receipt({
          mailbox_id: page.mailbox_id,
          log_id: page.log_id,
          gaps: page.gaps,
        });
        expect((await program.known()).gaps).toBe(false);
      },
    };
  }

  fact satisfies "a topic taken off";
  service.holdFanout(true);
  service.topic(A, { refused: "no_right" });
  expect((await program.known()).taken_off).toEqual(new Map([["no_right", [A]]]));
  service.topic(A);
  return {
    earlier,
    probe: async () => {
      service.growLog(3n);
      const before = await program.known();
      if (before.list_seq === null) throw new Error("no list stands");
      await write(program, {
        log_id: before.log_id,
        list_seq: before.list_seq,
        write: before.list_write as string,
      });
      const answer = await program.list();
      expect(answer).toEqual(
        expect.objectContaining({
          status: "changed",
          list: expect.objectContaining({ topics: [B], taken_off: new Map([["no_right", [A]]]) }),
        })
      );
      if (!("list" in answer)) throw new Error("the removal's list was not returned");
      const saved = await program.stored({ start: false, base: answer.list, saved: [A] });
      expect(saved.list).toEqual(expect.objectContaining({ topics: [B], taken_off: new Map() }));
      expect((await program.known()).taken_off).toEqual(new Map());
    },
  };
}

const IDENTITY = {
  log: "log_id",
  records: "records_id",
  mailboxes: "mailbox_id",
  fanout: "fanout_id",
} as const;

const ROWS = (Object.keys(CELLS) as Fact[]).flatMap((fact) =>
  (Object.keys(COLUMNS) as Column[]).map((column) => {
    const [counts, calls] = CELLS[fact][column];
    const title = `${fact}, ${column}: ${counts ? "still counts" : "counts no longer"} (${calls})`;
    return { title, fact, column, counts };
  })
);

test.each(ROWS)("$title", async ({ fact, column, counts }) => {
  const b = bench();
  const { earlier, probe } = await prepare(fact, b);
  expect(b.service.moment().records.sessions.get(SESSION)?.gaps ?? []).toEqual([]);
  const [store, id]: readonly [keyof Moment, string?] = COLUMNS[column];
  b.service.restore({ [store]: earlier[store] }, id === undefined ? {} : { [store]: id });
  if (column === "newLog") b.service.holdFanout(false);
  const heartbeat = await b.program.known();
  if (id !== undefined) {
    expect(heartbeat.gaps).toBe(true);
    const record = b.service.moment().records.sessions.get(SESSION);
    expect(record?.[IDENTITY[store]]).toBe(id);
    expect(record?.gaps).toContainEqual(expect.objectContaining({ kind: "lost" }));
    if (store === "records" || store === "fanout")
      expect(record?.gaps).toContainEqual(expect.objectContaining({ open_start: true }));
  }
  if (fact === "whole_wanted.above" && column === "newLog")
    expect(await b.program.list()).toEqual({ status: "no_list" });
  await probe(counts);
});

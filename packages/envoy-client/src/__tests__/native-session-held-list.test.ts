import { expect, test } from "bun:test";
import type { SessionList, SessionListChange } from "@legion/contracts/envoy-native";
import { messages } from "../../test/native/session-bench";
import { type LibraryCall, LibraryProgram } from "../../test/native/session-library";
import { A, B, bench, digest, HOUR, Program, SESSION } from "../../test/native/session-mail/bench";
import { status } from "../native/session";

type Bench = ReturnType<typeof bench>;
type WholeList = Omit<SessionListChange, "request_id" | "presence">;

const WITHIN = 10_000;
const PRESENCE_SHARE = 2_000;
const follow = (topic: string) => ({ id: `follow ${topic}`, topic, kind: "follow" }) as const;
const baseOf = ({ log_id, list_seq, write }: SessionList) => ({ log_id, list_seq, write });
/** The session's last entry in the log, without its age, which each call of the session renews. */
function entry(service: Bench["service"]) {
  const last = service.moment().log.lists.get(SESSION);
  if (last === undefined) throw new Error("the session has no entry");
  return { ended: last.ended, list: last.list, log_seq: last.log_seq };
}

/** The library's own step beside the service, with a network that can keep a whole list back. */
class HeldProgram extends LibraryProgram {
  readonly held: LibraryCall[] = [];
  readonly wholes: { readonly at: number; readonly request: WholeList }[] = [];
  readonly ends: { readonly at: number; readonly list_id: string }[] = [];
  keeps: (nth: number) => boolean = () => false;
  beforeWhole = async (): Promise<void> => {};

  protected override async asks(act: LibraryCall) {
    const { verb, request } = act.request;
    if (verb !== "list") return super.asks(act);
    const at = this.program.clock.now();
    if ("end" in request) this.ends.push({ at, list_id: request.list_id });
    else if (request.whole) {
      this.wholes.push({ at, request });
      if (this.keeps(this.wholes.length)) {
        this.held.push(act);
        return undefined;
      }
      await this.beforeWhole();
    }
    return super.asks(act);
  }

  async arrives([act] = this.held) {
    if (act === undefined) throw new Error("no whole list is kept back");
    const answer = await super.asks(act);
    if (answer === undefined || !("result" in answer)) throw new Error("no answer to the list");
    this.rig.event({ kind: "answer", call: act.call, answer }).run();
    await this.settles();
    return answer.result;
  }

  async ended(): Promise<void> {
    this.rig.event({ kind: "end", withinMs: WITHIN }).run();
    await this.settles();
    await this.passes(WITHIN - 1);
  }
}

const opened = (
  { service, clock }: Bench,
  name: string,
  options: ConstructorParameters<typeof LibraryProgram>[1]
) => new HeldProgram(new Program(service, clock, name), options);

const remembering = ({ log_id, list_seq, write, topics }: SessionList) => ({
  changes: [],
  isNew: false,
  savedList: { at: { logId: log_id, listSeq: list_seq, write }, topics },
});

/** The session is opened again after its end, and its next message comes once. */
async function opensAgain(all: Bench, { record }: HeldProgram, last_write: string) {
  const { service, store } = all;
  const again = await opened(all, "program-3", record.options).settles();
  expect(again.wholes).toMatchObject([{ request: { last_write } }]);
  expect(service.list(SESSION)?.topics).toEqual(record.options.savedList?.topics);
  store(9);
  await again.beats();
  await again.beats();
  expect(messages(again.rig)).toEqual([digest(9)]);
}

for (const isNull of [false, true])
  test(`${isNull ? "FO22.7" : "FO22.5"}: a whole list that was held up stores nothing after the own end of the list that its retry had stored`, async () => {
    const all = bench();
    const { service, program, pass } = all;
    const first = await program.signIn([A]);
    if (isNull) await pass(73 * HOUR);
    else await program.end(first.list_id);
    const last_write = isNull ? null : entry(service).list.write;
    const library = opened(all, "program-2", remembering(first));
    library.keeps = (nth) => nth === 1;
    await library.settles();
    await library.passes(5_000);
    const [held, retry, ...more] = library.wholes;
    expect(held?.request).toMatchObject({ last_write, base: baseOf(first), add: [A] });
    expect(retry?.request).toEqual(held?.request as WholeList);
    expect(more).toEqual([]);
    const stored = service.list(SESSION);
    await library.ended();
    expect(library.ends).toMatchObject([{ list_id: stored?.list_id }]);
    const end = entry(service);
    expect(end.ended).toBe(true);
    const calls = library.calls.length;
    expect(await library.arrives()).toMatchObject({
      status: "no_list",
      last_write: end.list.write,
    });
    expect(entry(service)).toEqual(end);
    expect(service.list(SESSION)).toBeUndefined();
    await library.passes(60_000);
    expect(library.calls).toHaveLength(calls);
    await opensAgain(all, library, end.list.write);
  });

/** The log goes back to an older list, which is renewed while the whole list that names its first writing is held up. */
async function renewedWhileHeld() {
  const all = bench();
  const { service, program } = all;
  const library = opened(all, "program-2", remembering(await program.signIn([A])));
  await library.settles();
  await library.beats();
  const { log, records } = service.moment();
  const older = service.list(SESSION);
  library.record.change(library.rig, [follow(B)]);
  await library.settles();
  const newer = service.list(SESSION);
  if (older === undefined || newer === undefined) throw new Error("no list is in force");
  expect(newer.list_id).toBe(older.list_id);
  await library.passes(6 * HOUR - 60_000);
  service.restore({ log, records });
  service.growLog(newer.list_seq + 4n);
  const confirmed = status(library.rig.state).listConfirmedAt;
  library.keeps = () => true;
  await library.beats();
  expect(library.wholes[0]?.request).toMatchObject({
    last_write: older.write,
    base: baseOf(newer),
    add: [A, B],
  });
  await library.passes(60_000);
  await library.beats();
  expect(entry(service)).toMatchObject({ ended: false, list: { write: older.write } });
  expect(entry(service).log_seq).toBeGreaterThan(newer.list_seq);
  expect(status(library.rig.state).listConfirmedAt).toBe(confirmed);
  return { all, library, older };
}

test("FO22.8: the end over a renewed list goes in time and has a name of its own, so the whole list that was held up stores nothing", async () => {
  const { all, library, older } = await renewedWhileHeld();
  const from = all.clock.now();
  await library.ended();
  expect(library.ends).toEqual([{ at: from + WITHIN - PRESENCE_SHARE, list_id: older.list_id }]);
  const end = entry(all.service);
  expect(end.ended).toBe(true);
  expect(end.list.write).not.toBe(older.write);
  expect(await library.arrives()).toMatchObject({ status: "no_list", last_write: end.list.write });
  expect(entry(all.service)).toEqual(end);
  await opensAgain(all, library, end.list.write);
});

test("FO22.9: a renewal alone leaves the whole list that was held up its place", async () => {
  const { all, library } = await renewedWhileHeld();
  const tries = library.wholes.length;
  expect(await library.arrives()).toMatchObject({ status: "stored", list: { topics: [A, B] } });
  expect(library.record.options.savedList?.at.write).toBe(entry(all.service).list.write);
  expect(library.record.gaps).toHaveLength(1);
  all.store(1);
  await library.beats();
  await library.passes(60_000);
  expect(messages(library.rig)).toEqual([digest(1)]);
  expect(library.wholes).toHaveLength(tries);
});

test("FO22.11: each further no_list with another write is answered with that write, at once and then after growing pauses", async () => {
  const all = bench();
  const { service, clock, program } = all;
  const first = await program.signIn([A]);
  await program.end(first.list_id);
  const names: (string | null)[] = [entry(service).list.write];
  const other = new Program(service, clock, "another program");
  const library = opened(all, "program-2", { ...remembering(first), changes: [follow(B)] });
  library.beforeWhole = async () => {
    if (names.length > 6) return;
    await other.list();
    await other.end((await other.stored({ whole: true, add: [B] })).list.list_id);
    names.push(entry(service).list.write);
  };
  const from = clock.now();
  await library.settles();
  await library.passes(200_000);
  expect(new Set(names).size).toBe(7);
  expect(library.wholes.map(({ request }) => request.last_write)).toEqual(names);
  expect(library.wholes.map(({ at }) => at - from)).toEqual([
    0, 0, 5_000, 15_000, 35_000, 65_000, 95_000,
  ]);
  for (const { request } of library.wholes)
    expect(request).toMatchObject({ start: true, base: baseOf(first), add: [A], remove: [] });
  expect(library.record.saved.filter(({ listWasAsked }) => listWasAsked)).toHaveLength(1);
  expect(library.rig.acts.filter(({ kind }) => kind === "whole")).toEqual([]);
  expect(library.lists().at(-1)?.request).toMatchObject({ whole: false, add: [B] });
  expect(service.list(SESSION)?.topics).toEqual([A, B]);
});

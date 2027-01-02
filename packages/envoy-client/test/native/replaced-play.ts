import type { HostWord } from "../../src/native/host";
import { openSessionMail } from "../../src/native/mail-open";
import { envelopeText } from "./envelope-text";
import { SESSION as A, rightsTo } from "./hub-bench";
import { Bench } from "./mail-bench";
import type { Fault } from "./session-mail/types";
import { sessionNo } from "./session-mail/words";

const C = sessionNo(1);
const B = sessionNo(2);
const BOXES = { A, B, C } as const;
const ALL = rightsTo("ACME", "SIDE");
const BEHIND = 30;
const ENDS_BY_MS = 20 * 60_000;
/** A heartbeat later, and the pause after it. */
const SETTLED_MS = 130_000;
const MOST_REFUSALS = 12;

const id = (n: number) => n.toString(16).padStart(64, "0");

/** C has replaced A and B, and its host has the message `m1` open. Thirty more messages lie behind it. */
export interface Play {
  /** The mailboxes that have `m1`. */
  readonly lies: "AB" | "B" | "AC" | "ABC" | "BC" | "C";
  /** What the host says of it. The library itself cannot read an `unreadable` one. */
  readonly word: "handled" | "not-now" | "never" | "unreadable";
  /** Which sessions run again, one after another, and whether the first of them ends again. */
  readonly moves: "none" | "A" | "A, gone" | "B" | "A and B" | "A, then B";
  /** The word comes before they move, as they have just moved, or once C has heard of it. */
  readonly says: "before" | "at once" | "after";
  readonly cuts: readonly ("before the word" | "after the word" | "after the moves" | "last")[];
  /** What becomes of the first calls that carry the word. Where it is `unavailable`, the service answers every call so for half a second. */
  readonly calls:
    | "in time"
    | "unavailable"
    | "4 s late"
    | "20 s late"
    | "answer lost"
    | "request lost";
  /** The project of `m1` goes from the rights of C as the sessions move. */
  readonly project: "stays" | "goes" | "comes back";
  /** C has handled everything before, and an operator gives it again. */
  readonly isGivenAgain?: true;
}

const FAULTS: Partial<Record<Play["calls"], Fault>> = {
  "4 s late": { answer: { lateBy: 4_000 } },
  "20 s late": { answer: { lateBy: 20_000 } },
  "answer lost": { answer: "lost" },
  "request lost": { request: "lost" },
};

const TOLD: Record<Play["project"], string> = {
  stays: "",
  goes: "project-lost",
  "comes back": "project-lost,project-back",
};

export const nameOf = ({ lies, word, moves, says, cuts, calls, project, isGivenAgain }: Play) =>
  [
    `m1 in ${lies}${isGivenAgain ? " again" : ""}`,
    `${word} ${says}`,
    `moves ${moves}`,
    `calls ${calls}`,
    `project ${project}`,
    ...(cuts.length === 0 ? [] : [`cut ${cuts.join(" and ")}`]),
  ].join(", ");

/** Plays it to its end, and says what an agent would lose or hear twice. */
export async function play(of: Play): Promise<readonly string[]> {
  const faults: string[] = [];
  const bench = new Bench();
  bench.rights(["ACME", "SIDE"]);
  for (const session of [A, B, C]) bench.service.predecessor(session, "ended", ALL);
  const first = of.word === "unreadable" ? "unreadable" : "m1";
  const boxes = (["A", "B", "C"] as const).filter((box) => of.lies.includes(box));
  for (const box of boxes)
    bench.service.store(BOXES[box], {
      id: id(1),
      body: envelopeText("m1"),
      project: "SIDE",
      ...(of.word === "unreadable" ? { kind: "unreadable" } : {}),
    });
  const behind = of.moves.includes("B") || !of.lies.includes("B") ? C : B;
  for (let n = 2; n < 2 + BEHIND; n++)
    bench.service.store(behind, { id: id(n), body: envelopeText(`m${n}`), project: "ACME" });

  let isHeld = of.isGivenAgain === true;
  bench.onGive = () => {
    bench.hold = bench.seen.at(-1) === first && !isHeld ? "session" : undefined;
    if (bench.hold !== undefined) isHeld = true;
  };
  const opening = bench.opening(C);
  const replaced = [{ session: A }, { session: B }];
  const start = { ...opening.start, projectRecord: "none", replaced } as const;
  const mail = openSessionMail({ ...opening, start });
  await bench.run(3_000);
  if (of.isGivenAgain) {
    isHeld = false;
    for (const session of [A, B, C]) bench.service.giveAgain(session);
    await bench.run(SETTLED_MS);
  }

  const cutIf = async (at: Play["cuts"][number]): Promise<void> => {
    if (!of.cuts.includes(at)) return;
    bench.break();
    await bench.run(2_000);
    bench.comeBack(C);
    await bench.run(1_500);
  };
  const say = async (): Promise<void> => {
    const isRefusal = of.word === "never" || of.word === "unreadable";
    const verb = isRefusal && !of.isGivenAgain ? "refuse" : "receipt";
    const fault = FAULTS[of.calls];
    if (fault !== undefined) bench.service.plan(verb, fault, fault, fault);
    if (of.calls === "unavailable") bench.service.settings.unavailable = 30_000;
    const word: HostWord = of.word === "unreadable" ? "handled" : of.word;
    if (bench.open.has(first)) bench.answer(first, word);
    else faults.push("the host did not have m1 open");
    await bench.run(500);
    delete bench.service.settings.unavailable;
    await cutIf("after the word");
  };
  const settle = () => bench.run(of.says === "at once" ? 20_000 : 95_000);

  await cutIf("before the word");
  if (of.says === "before") await say();
  if (of.moves.startsWith("A")) bench.service.predecessor(A, "live", ALL);
  if (of.moves === "B" || of.moves === "A and B") bench.service.predecessor(B, "live", ALL);
  if (of.project !== "stays") bench.rights(["ACME"]);
  await settle();
  if (of.moves === "A, gone") bench.service.predecessor(A, "ended", ALL);
  if (of.moves === "A, then B") bench.service.predecessor(B, "live", ALL);
  if (of.moves === "A, gone" || of.moves === "A, then B") await settle();
  await cutIf("after the moves");
  if (of.says !== "before") await say();
  if (of.project === "comes back") bench.rights(["ACME", "SIDE"]);
  await cutIf("last");

  const texts = Array.from({ length: BEHIND }, (_, n) => `m${n + 2}`);
  const times = of.isGivenAgain ? 2 : 1;
  const came = (text: string) => bench.seen.filter((one) => one === text).length;
  const until = bench.clock.now() + ENDS_BY_MS;
  while (bench.clock.now() < until && texts.some((text) => came(text) < times))
    await bench.run(10_000);
  await bench.run(SETTLED_MS);

  const missing = texts.filter((text) => came(text) < times);
  if (missing.length > 0) faults.push(`${missing.length} of ${BEHIND} did not come`);
  const twice = texts.filter((text) => came(text) > times);
  if (twice.length > 0) faults.push(`${twice.length} came once more`);
  const order = bench.seen.filter((text) => text !== first && text !== "gap");
  const inOrder = Array.from({ length: times }, () => texts).flat();
  if (missing.length + twice.length === 0 && order.join() !== inOrder.join())
    faults.push("not in their order");
  const runs = {
    A: of.moves.startsWith("A") && of.moves !== "A, gone",
    B: of.moves.includes("B"),
    C: false,
  };
  const isStillRead = boxes.some((box) => !runs[box]);
  const most = times + (of.word === "not-now" ? 1 : 0);
  const least = isStillRead && of.project === "stays" ? most : times;
  if (came(first) < least || came(first) > most) faults.push(`m1 came ${came(first)} times`);
  const told = bench.news.flatMap(({ notices = [] }) => notices.map(({ kind }) => kind)).join();
  if (told !== TOLD[of.project]) faults.push(`the host was told: ${told || "nothing"}`);
  const { records, mailboxes } = bench.service.snapshot();
  const record = records.sessions.get(behind);
  const at = behind === C ? record?.place.seq : record?.others_place?.seq;
  const last = mailboxes.entries.get(behind)?.at(-1)?.seq;
  if (at !== last) faults.push(`the place stays at ${at} of ${last}`);
  if ([A, B, C].some((session) => records.sessions.get(session)?.given_again !== undefined))
    faults.push("what was given again is never confirmed");
  const refusals = bench.calls("refuse").length;
  if (refusals > MOST_REFUSALS) faults.push(`${refusals} refusals went out`);
  await mail.close(0);
  return faults;
}

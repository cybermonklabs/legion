import { describe, expect, test } from "bun:test";
import { Timeline } from "../../test/native/role-mail-runs/timeline";
import { T0 } from "./records-test-fixtures";
import { movingWords, silentWords } from "./session-mail-words";
import { createSessionOutage, createToldSilences, type ToldSilences } from "./session-outage";

const MINUTE = 60_000;
const MAIL_WAIT = 150_000;
const ROLE = { role: "deployer", project: "project-a" };
const SILENCE = silentWords(T0);
const AGAIN = movingWords();
const PATHS = ["relay", "native"] as const;

function sessionIn(told: ToldSilences = new Set()) {
  const clock = new Timeline(T0, 20);
  const read: string[] = [];
  const outcomes: Promise<boolean>[] = [];
  const note = (text: string): Promise<boolean> => {
    read.push(text);
    return outcomes.shift() ?? Promise.resolve(true);
  };
  const outage = createSessionOutage({ clock, note, told });
  return { outage, read, outcomes, pass: (ms: number) => clock.runUntil(clock.now() + ms) };
}

describe("an outage that lasts beyond the library that told it", () => {
  test.each(PATHS.flatMap((path) => [1, 5].map((minutes) => ({ path, minutes }))))(
    "a silent connection is two lines where one stands on the $path path after $minutes minutes",
    async ({ path, minutes }) => {
      const { outage, read, pass } = sessionIn();
      outage.silent("presence", T0);
      outage.libraryStopped();
      await pass(minutes * MINUTE);
      const isToldByPath = minutes >= 2;
      if (isToldByPath) outage.tellPath({ kind: "silent", text: "a second line" });
      expect(read).toEqual([SILENCE]);

      if (isToldByPath) outage.tellPath({ kind: "recovered", text: AGAIN });
      outage.connectionOf(path)(true);
      expect(read).toEqual([SILENCE, AGAIN]);
      await pass(MAIL_WAIT);
      outage.tellPath({ kind: "silent", text: "the next outage" });
      expect(read).toEqual([SILENCE, AGAIN, "the next outage"]);
    }
  );

  test.each([1, 5])(
    "silent mail is two lines where the relay stands after %d minutes",
    async (minutes) => {
      const { outage, read, pass } = sessionIn();
      outage.silent("presence", T0);
      outage.silent("mail", T0);
      outage.libraryStopped();
      await pass(minutes * MINUTE);
      expect(read).toEqual([SILENCE]);
      outage.connectionOf("relay")(true);
      expect(read).toEqual([SILENCE, AGAIN]);
    }
  );

  test.each([1, 5])(
    "silent mail moves again under a new library that tells no silence, %d minutes later",
    async (minutes) => {
      const { outage, read, pass } = sessionIn();
      outage.silent("mail", T0);
      outage.libraryStopped();
      await pass(minutes * MINUTE);
      outage.connectionOf("native")(true);
      await pass(MAIL_WAIT - 1);
      expect(read).toEqual([SILENCE]);
      await pass(1);
      expect(read).toEqual([SILENCE, AGAIN]);
    }
  );

  test.each([1, 5])(
    "silent mail that stands still under a new library too moves only by its word, %d minutes later",
    async (minutes) => {
      const { outage, read, pass } = sessionIn();
      outage.silent("mail", T0);
      outage.libraryStopped();
      await pass(minutes * MINUTE);
      outage.connectionOf("native")(true);
      await pass(2 * MINUTE);
      outage.silent("mail", T0 + MINUTE);
      await pass(10 * MINUTE);
      expect(read).toEqual([SILENCE]);
      outage.answers("mail");
      expect(read).toEqual([SILENCE, AGAIN]);
    }
  );

  test("a break of the new connection begins the wait for silent mail again", async () => {
    const { outage, read, pass } = sessionIn(new Set(["mail"]));
    const report = outage.connectionOf("native");
    report(true);
    await pass(2 * MINUTE);
    report(false);
    await pass(2 * MINUTE);
    report(true);
    await pass(MINUTE);
    report(true);
    await pass(MAIL_WAIT - MINUTE - 1);
    expect(read).toEqual([]);
    await pass(1);
    expect(read).toEqual([AGAIN]);
  });

  test("a new library that stops before the wait is over leaves the silent mail to the next one", async () => {
    const { outage, read, pass } = sessionIn(new Set(["mail"]));
    outage.connectionOf("native")(true);
    await pass(MINUTE);
    outage.libraryStopped();
    await pass(MAIL_WAIT);
    expect(read).toEqual([]);
    outage.connectionOf("relay")(true);
    expect(read).toEqual([AGAIN]);
  });
});

describe("a role's silence when its library stops", () => {
  test("one that was told ends with the next connection", async () => {
    const { outage, read, pass } = sessionIn();
    outage.roleSilent(ROLE, T0);
    await pass(2 * MINUTE);
    outage.libraryStopped();
    outage.tellPath({ kind: "silent", text: "a second line" });
    outage.connectionOf("relay")(true);
    expect(read).toEqual([silentWords(T0, "deployer"), AGAIN]);
  });

  test("one that was told, and whose end waited for the claim, ends so too", async () => {
    const { outage, read, pass } = sessionIn();
    outage.roleSilent(ROLE, T0);
    outage.releaseRole(ROLE);
    outage.claimRole(ROLE);
    await pass(2 * MINUTE);
    outage.roleAnswers(ROLE);
    expect(read).toEqual([silentWords(T0, "deployer")]);
    outage.libraryStopped();
    outage.connectionOf("relay")(true);
    expect(read).toEqual([silentWords(T0, "deployer"), AGAIN]);
  });

  test("one that was not told is forgotten", async () => {
    const { outage, read, pass } = sessionIn();
    outage.roleSilent(ROLE, T0);
    await pass(MINUTE);
    outage.libraryStopped();
    await pass(5 * MINUTE);
    outage.connectionOf("native")(true);
    outage.roleHeld(ROLE);
    await pass(5 * MINUTE);
    expect(read).toEqual([]);
  });
});

describe("a line that did not reach the conversation", () => {
  const ROLE_SILENCE = silentWords(T0, "deployer");

  test("has no end, and the next source tells the silence", async () => {
    const { outage, read, outcomes, pass } = sessionIn();
    outcomes.push(Promise.resolve(false));
    outage.silent("presence", T0);
    await pass(0);
    outage.answers("presence");
    expect(read).toEqual([SILENCE]);
    outage.silent("mail", T0);
    await pass(0);
    outage.answers("mail");
    expect(read).toEqual([SILENCE, SILENCE, AGAIN]);
  });

  test.each([
    [true, [AGAIN]],
    [false, []],
  ] as const)(
    "a silence that ends before its line is known to stand (%p) keeps the order",
    async (isShown, end) => {
      const { outage, read, outcomes, pass } = sessionIn();
      const line = Promise.withResolvers<boolean>();
      outcomes.push(line.promise);
      outage.silent("presence", T0);
      outage.answers("presence");
      outage.silent("mail", T0 + MINUTE);
      await pass(0);
      expect(read).toEqual([SILENCE]);
      line.resolve(isShown);
      await pass(0);
      expect(read).toEqual([SILENCE, ...end, silentWords(T0 + MINUTE)]);
    }
  );

  test("a role's line is written again after its wait, and then has an end", async () => {
    const { outage, read, outcomes, pass } = sessionIn();
    outcomes.push(Promise.resolve(false));
    outage.roleSilent(ROLE, T0);
    await pass(2 * MINUTE);
    expect(read).toEqual([ROLE_SILENCE]);
    await pass(2 * MINUTE);
    expect(read).toEqual([ROLE_SILENCE, ROLE_SILENCE]);
    outage.roleAnswers(ROLE);
    expect(read).toEqual([ROLE_SILENCE, ROLE_SILENCE, movingWords("deployer")]);
  });

  test("a silent role is told after the session's own line failed", async () => {
    const { outage, read, outcomes, pass } = sessionIn();
    outcomes.push(Promise.resolve(false));
    outage.roleSilent(ROLE, T0);
    outage.silent("presence", T0);
    await pass(2 * MINUTE);
    expect(read).toEqual([SILENCE, ROLE_SILENCE]);
  });

  test("a role's line that fails after its library stopped leaves no end to tell", async () => {
    const { outage, read, outcomes, pass } = sessionIn();
    const line = Promise.withResolvers<boolean>();
    outcomes.push(line.promise);
    outage.roleSilent(ROLE, T0);
    await pass(2 * MINUTE);
    outage.libraryStopped();
    line.resolve(false);
    await pass(0);
    outage.connectionOf("relay")(true);
    expect(read).toEqual([ROLE_SILENCE]);
  });
});

test("what was told belongs to the session and not to its open host", () => {
  const toldIn = createToldSilences();
  const before = sessionIn(toldIn("session-a"));
  before.outage.silent("presence", T0);
  before.outage.silent("mail", T0);
  before.outage.libraryStopped();

  const other = sessionIn(toldIn("session-b"));
  other.outage.connectionOf("relay")(true);
  expect(other.read).toEqual([]);

  const again = sessionIn(toldIn("session-a"));
  again.outage.connectionOf("relay")(true);
  expect([before.read, again.read]).toEqual([[SILENCE], [AGAIN]]);
});

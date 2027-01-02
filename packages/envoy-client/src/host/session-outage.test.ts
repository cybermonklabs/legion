import { describe, expect, test } from "bun:test";
import { Timeline } from "../../test/native/role-mail-runs/timeline";
import { T0 } from "./records-test-fixtures";
import { mailSilentWords, movingWords, silentWords, statusWords } from "./session-mail-words";
import {
  createSessionOutage,
  createToldSilences,
  owedEndIds,
  type SessionOutage,
  type ToldSilences,
} from "./session-outage";

const MINUTE = 60_000;
const MAIL_WAIT = 150_000;
const ROLE = { role: "deployer", project: "project-a" };
const SILENCE = silentWords(T0);
const MAIL_SILENCE = mailSilentWords(T0);
const AGAIN = movingWords();

function sessionIn(told: ToldSilences = new Set(), saved: string[] = []) {
  const clock = new Timeline(T0, 20);
  const read: string[] = [];
  const outcomes: Promise<boolean>[] = [];
  const saves: boolean[] = [];
  const note = (text: string): Promise<boolean> => {
    read.push(text);
    return outcomes.shift() ?? Promise.resolve(true);
  };
  const save = async (notices: readonly { readonly id: string }[]): Promise<boolean> => {
    const isSaved = saves.shift() ?? true;
    if (isSaved) saved.push(...notices.map(({ id }) => id));
    return isSaved;
  };
  const outage = createSessionOutage({ clock, note, save, told });
  const pass = (ms: number): Promise<void> => clock.runUntil(clock.now() + ms);
  return { outage, read, outcomes, saves, saved, pass };
}

function resumed(saved: string[]) {
  const next = sessionIn(new Set(), saved);
  next.outage.resume([...saved]);
  return next;
}

describe("an outage that lasts beyond the library that told it", () => {
  test.each([1, 5])(
    "a silent connection is two lines where one stands after %d minutes",
    async (minutes) => {
      const { outage, read, pass } = sessionIn();
      outage.silent("presence", T0);
      outage.libraryStopped();
      await pass(minutes * MINUTE);
      const isToldByPath = minutes >= 2;
      if (isToldByPath) outage.tellPath({ kind: "silent", text: "a second line" });
      await pass(0);
      expect(read).toEqual([SILENCE]);

      if (isToldByPath) outage.tellPath({ kind: "recovered", text: AGAIN });
      outage.connection()(true);
      await pass(0);
      expect(read).toEqual([SILENCE, AGAIN]);
      await pass(MAIL_WAIT);
      outage.tellPath({ kind: "silent", text: "the next outage" });
      await pass(0);
      expect(read).toEqual([SILENCE, AGAIN, "the next outage"]);
    }
  );

  test.each([1, 5])(
    "a silent connection with silent mail is two lines where one stands after %d minutes",
    async (minutes) => {
      const { outage, read, pass } = sessionIn();
      outage.silent("presence", T0);
      outage.silent("mail", T0);
      outage.libraryStopped();
      await pass(minutes * MINUTE);
      await pass(0);
      expect(read).toEqual([SILENCE]);
      outage.connection()(true);
      await pass(MAIL_WAIT);
      await pass(0);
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
      outage.connection()(true);
      await pass(MAIL_WAIT - 1);
      await pass(0);
      expect(read).toEqual([MAIL_SILENCE]);
      await pass(1);
      await pass(0);
      expect(read).toEqual([MAIL_SILENCE, AGAIN]);
    }
  );

  test.each([1, 5])(
    "silent mail that stands still under a new library too moves only by its word, %d minutes later",
    async (minutes) => {
      const { outage, read, pass } = sessionIn();
      outage.silent("mail", T0);
      outage.libraryStopped();
      await pass(minutes * MINUTE);
      outage.connection()(true);
      await pass(2 * MINUTE);
      outage.silent("mail", T0 + MINUTE);
      await pass(10 * MINUTE);
      await pass(0);
      expect(read).toEqual([MAIL_SILENCE]);
      outage.answers("mail");
      await pass(0);
      expect(read).toEqual([MAIL_SILENCE, AGAIN]);
    }
  );

  test("a break of the new connection begins the wait for silent mail again", async () => {
    const { outage, read, pass } = sessionIn(new Set(["mail"]));
    const report = outage.connection();
    report(true);
    await pass(2 * MINUTE);
    report(false);
    await pass(2 * MINUTE);
    report(true);
    await pass(MINUTE);
    report(true);
    await pass(MAIL_WAIT - MINUTE - 1);
    await pass(0);
    expect(read).toEqual([]);
    await pass(1);
    await pass(0);
    expect(read).toEqual([AGAIN]);
  });

  test("a new library that stops before the wait is over leaves the silent mail to the next one", async () => {
    const { outage, read, pass } = sessionIn(new Set(["mail"]));
    outage.connection()(true);
    await pass(MINUTE);
    outage.libraryStopped();
    await pass(MAIL_WAIT);
    await pass(0);
    expect(read).toEqual([]);
    outage.connection()(true);
    await pass(MAIL_WAIT);
    await pass(0);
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
    outage.connection()(true);
    await pass(MAIL_WAIT);
    await pass(0);
    expect(read).toEqual([silentWords(T0, "deployer"), AGAIN]);
  });

  test("one that was told, and whose end waited for the claim, ends so too", async () => {
    const { outage, read, pass } = sessionIn();
    outage.releaseRole(ROLE);
    outage.claimRole(ROLE);
    outage.roleSilent(ROLE, T0);
    await pass(2 * MINUTE);
    outage.roleAnswers(ROLE);
    await pass(0);
    expect(read).toEqual([silentWords(T0, "deployer")]);
    outage.libraryStopped();
    outage.connection()(true);
    await pass(MAIL_WAIT);
    await pass(0);
    expect(read).toEqual([silentWords(T0, "deployer"), AGAIN]);
  });

  test("one that was not told is forgotten", async () => {
    const { outage, read, pass } = sessionIn();
    outage.roleSilent(ROLE, T0);
    await pass(MINUTE);
    outage.libraryStopped();
    await pass(5 * MINUTE);
    outage.connection()(true);
    outage.roleHeld(ROLE);
    await pass(5 * MINUTE);
    await pass(0);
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
    await pass(0);
    expect(read).toEqual([SILENCE]);
    outage.silent("mail", T0);
    await pass(0);
    outage.answers("mail");
    await pass(0);
    expect(read).toEqual([SILENCE, MAIL_SILENCE, AGAIN]);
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
      expect(read).toEqual([SILENCE, ...end, mailSilentWords(T0 + MINUTE)]);
    }
  );

  test("a role's line is written again after its wait, and then has an end", async () => {
    const { outage, read, outcomes, pass } = sessionIn();
    outcomes.push(Promise.resolve(false));
    outage.roleSilent(ROLE, T0);
    await pass(2 * MINUTE);
    await pass(0);
    expect(read).toEqual([ROLE_SILENCE]);
    await pass(2 * MINUTE);
    await pass(0);
    expect(read).toEqual([ROLE_SILENCE, ROLE_SILENCE]);
    outage.roleAnswers(ROLE);
    await pass(0);
    expect(read).toEqual([ROLE_SILENCE, ROLE_SILENCE, movingWords("deployer")]);
  });

  test("a silent role is told after the session's own line failed", async () => {
    const { outage, read, outcomes, pass } = sessionIn();
    outcomes.push(Promise.resolve(false));
    outage.roleSilent(ROLE, T0);
    outage.silent("presence", T0);
    await pass(2 * MINUTE);
    await pass(0);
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
    outage.connection()(true);
    await pass(MAIL_WAIT);
    await pass(0);
    expect(read).toEqual([ROLE_SILENCE]);
  });
});

describe("a refusal after which no messages arrive", () => {
  const REFUSED = statusWords({ kind: "no-rights" });
  const NO_PATH = "the path is not known";
  const OTHER = statusWords({ kind: "presence-refused", code: "too_old" });
  const refusals = [
    {
      side: "the path",
      refuse: (outage: SessionOutage, text = REFUSED) => outage.refused("path", text),
      end: (outage: SessionOutage) => outage.connection()(true),
    },
    {
      side: "the mail",
      refuse: (outage: SessionOutage, text = REFUSED) => outage.refused("refusal", text),
      end: (outage: SessionOutage) => outage.mailFlows(),
    },
  ] as const;

  test("of a path has its end once a connection stands", async () => {
    const { outage, read, pass } = sessionIn();
    outage.tellPath({ kind: "unknown", text: NO_PATH });
    await pass(MAIL_WAIT);
    expect(read).toEqual([NO_PATH]);
    outage.connection()(true);
    await pass(0);
    expect(read).toEqual([NO_PATH, AGAIN]);
  });

  test("of a sign-in has its end where the next connection takes the place of one that stands", async () => {
    const { outage, read, pass } = sessionIn();
    const report = outage.connection();
    report(true);
    outage.refused("path", REFUSED);
    report(true);
    await pass(0);
    expect(read).toEqual([REFUSED, AGAIN]);
  });

  test("of the mail stays while only the connection stands", async () => {
    const { outage, read, pass } = sessionIn();
    outage.refused("refusal", REFUSED);
    outage.connection()(true);
    await pass(2 * MAIL_WAIT);
    expect(read).toEqual([REFUSED]);
    outage.mailFlows();
    outage.mailFlows();
    await pass(0);
    expect(read).toEqual([REFUSED, AGAIN]);
  });

  test("during a silence is told too, and both have one end", async () => {
    const { outage, read, pass } = sessionIn();
    outage.silent("presence", T0);
    outage.refused("refusal", REFUSED);
    outage.refused("refusal", REFUSED);
    outage.mailFlows();
    await pass(0);
    expect(read).toEqual([SILENCE, REFUSED]);
    outage.answers("presence");
    await pass(0);
    expect(read).toEqual([SILENCE, REFUSED, AGAIN]);
  });

  test.each(refusals)("of $side has its end once in the next program", async ({ refuse }) => {
    const { outage, saved, pass } = sessionIn();
    refuse(outage);
    await pass(0);
    for (const reads of [[AGAIN], []]) {
      const next = sessionIn(new Set(), saved);
      next.outage.resume([...saved]);
      next.outage.connection()(true);
      await next.pass(MAIL_WAIT);
      await next.pass(0);
      expect(next.read).toEqual(reads);
    }
  });

  test.each([1, 5])(
    "of the mail that the next program hears again ends only with that one's mail, %d minutes later",
    async (minutes) => {
      const { outage, saved, pass } = sessionIn();
      outage.refused("refusal", REFUSED);
      await pass(0);
      const next = sessionIn(new Set(), saved);
      next.outage.resume([...saved]);
      next.outage.connection()(true);
      next.outage.refused("refusal", REFUSED);
      await next.pass(minutes * MINUTE);
      expect(next.read).toEqual([]);
      next.outage.mailFlows();
      await next.pass(0);
      expect(next.read).toEqual([AGAIN]);
    }
  );

  test.each(refusals)(
    "of $side is not told again by the next program, another one is, and both have one end",
    async ({ refuse, end }) => {
      const { outage, saved, pass } = sessionIn();
      refuse(outage);
      await pass(0);
      const next = resumed(saved);
      refuse(next.outage);
      refuse(next.outage, OTHER);
      refuse(next.outage);
      await next.pass(0);
      expect(next.read).toEqual([OTHER]);
      end(next.outage);
      await next.pass(MAIL_WAIT);
      expect(next.read).toEqual([OTHER, AGAIN]);
      const last = resumed(saved);
      refuse(last.outage);
      await last.pass(0);
      expect(last.read).toEqual([REFUSED]);
    }
  );

  test("that came during a silence is not told again by the next program either", async () => {
    const { outage, saved, pass } = sessionIn();
    outage.silent("presence", T0);
    outage.refused("refusal", REFUSED);
    await pass(0);
    const next = resumed(saved);
    next.outage.refused("refusal", REFUSED);
    await next.pass(0);
    expect(next.read).toEqual([]);
    next.outage.mailFlows();
    await next.pass(0);
    expect(next.read).toEqual([AGAIN]);
  });

  test("is told again in the next program once mail has arrived there", async () => {
    const { outage, saved, pass } = sessionIn();
    outage.refused("refusal", REFUSED);
    await pass(0);
    const next = resumed(saved);
    next.outage.mailFlows();
    next.outage.refused("refusal", REFUSED);
    await next.pass(0);
    expect(next.read).toEqual([REFUSED]);
  });

  test("is told again after a silence that the controller told, and all have one end", async () => {
    const { outage, read, pass } = sessionIn();
    outage.refused("refusal", REFUSED);
    outage.tellPath({ kind: "silent", text: "not read" });
    outage.refused("refusal", REFUSED);
    outage.tellPath({ kind: "recovered", text: AGAIN });
    await pass(0);
    expect(read).toEqual([REFUSED, REFUSED]);
    outage.mailFlows();
    await pass(0);
    expect(read).toEqual([REFUSED, REFUSED, AGAIN]);
  });

  test("whose line did not reach the conversation during a silence is told the next time", async () => {
    const { outage, read, outcomes, pass } = sessionIn();
    outcomes.push(Promise.resolve(true), Promise.resolve(false));
    outage.silent("presence", T0);
    outage.refused("refusal", REFUSED);
    await pass(0);
    outage.refused("refusal", REFUSED);
    await pass(0);
    expect(read).toEqual([SILENCE, REFUSED, REFUSED]);
  });

  test("has its end, also in the next program, where the silence before it was not saved", async () => {
    const { outage, read, saves, saved, pass } = sessionIn();
    saves.push(false);
    outage.silent("presence", T0);
    outage.refused("refusal", REFUSED);
    await pass(0);
    expect(read).toEqual([REFUSED]);
    const next = resumed([...saved]);
    next.outage.connection()(true);
    await next.pass(MAIL_WAIT);
    await next.pass(0);
    expect(next.read).toEqual([AGAIN]);
    outage.mailFlows();
    outage.answers("presence");
    await pass(0);
    expect(read).toEqual([REFUSED, AGAIN]);
  });

  test.each([
    { next: "mail", comes: (outage: SessionOutage) => outage.mailFlows() },
    { next: "connection", comes: (outage: SessionOutage) => outage.connection()(true) },
  ])(
    "whose end did not reach the conversation has it with the next $next, once",
    async ({ comes }) => {
      const { outage, read, outcomes, saved, pass } = sessionIn();
      outcomes.push(Promise.resolve(true), Promise.resolve(false));
      outage.refused("refusal", REFUSED);
      outage.mailFlows();
      await pass(MAIL_WAIT);
      expect(read).toEqual([REFUSED, AGAIN]);
      expect(owedEndIds(saved)).toHaveLength(1);
      comes(outage);
      comes(outage);
      await pass(0);
      comes(outage);
      await pass(0);
      expect(read).toEqual([REFUSED, AGAIN, AGAIN]);
      expect(owedEndIds(saved)).toEqual([]);
    }
  );

  test("whose end did not reach the conversation shares the end of the silence after it", async () => {
    const { outage, read, outcomes, saved, pass } = sessionIn();
    outcomes.push(Promise.resolve(true), Promise.resolve(false));
    outage.refused("refusal", REFUSED);
    outage.mailFlows();
    await pass(0);
    outage.silent("presence", T0);
    outage.mailFlows();
    await pass(0);
    expect(read).toEqual([REFUSED, AGAIN, SILENCE]);
    outage.answers("presence");
    outage.mailFlows();
    await pass(0);
    expect(read).toEqual([REFUSED, AGAIN, SILENCE, AGAIN]);
    expect(owedEndIds(saved)).toEqual([]);
  });

  test.each([
    { how: "once, after the role answers", ends: "roleAnswers", reads: [movingWords(ROLE.role)] },
    { how: "no more, after the role is gone", ends: "roleGone", reads: [] },
  ] as const)(
    "whose end did not reach the conversation, of a role that is silent again, has it $how",
    async ({ ends, reads }) => {
      const { outage, read, outcomes, pass } = sessionIn();
      outcomes.push(Promise.resolve(true), Promise.resolve(false));
      outage.roleSilent(ROLE, T0);
      await pass(MAIL_WAIT);
      outage.roleAnswers(ROLE);
      await pass(0);
      expect(read.splice(0)).toEqual([silentWords(T0, ROLE.role), movingWords(ROLE.role)]);
      outage.roleSilent(ROLE, T0);
      outage.mailFlows();
      await pass(0);
      expect(read).toEqual([]);
      outage[ends](ROLE);
      outage.mailFlows();
      outage.mailFlows();
      await pass(0);
      expect(read).toEqual([...reads]);
    }
  );

  test("of the mail ends once a later connection has stood for its time, where its library has stopped", async () => {
    const { outage, read, pass } = sessionIn();
    outage.refused("refusal", REFUSED);
    outage.libraryStopped();
    outage.connection()(true);
    await pass(MAIL_WAIT);
    await pass(0);
    expect(read).toEqual([REFUSED, AGAIN]);
  });
});

test("what was told belongs to the session and not to its open host", async () => {
  const toldIn = createToldSilences();
  const before = sessionIn(toldIn("session-a"));
  before.outage.silent("presence", T0);
  before.outage.silent("mail", T0);
  before.outage.libraryStopped();
  await before.pass(0);

  const other = sessionIn(toldIn("session-b"));
  other.outage.connection()(true);
  await other.pass(MAIL_WAIT);
  await other.pass(0);
  expect(other.read).toEqual([]);

  const again = sessionIn(toldIn("session-a"));
  again.outage.connection()(true);
  await again.pass(MAIL_WAIT);
  await again.pass(0);
  expect([before.read, again.read]).toEqual([[SILENCE], [AGAIN]]);
});

describe("an outage that the program before this one told", () => {
  test.each([
    { killed: "before its line shows", isShown: false },
    { killed: "after its line shows", isShown: true },
  ])("has its end once, where that program was killed $killed", async ({ isShown }) => {
    const { outage, outcomes, saved, pass } = sessionIn();
    if (!isShown) outcomes.push(Promise.withResolvers<boolean>().promise);
    outage.silent("presence", T0);
    await pass(0);
    const next = resumed(saved);
    await next.pass(0);
    expect(next.read).toEqual([]);
    next.outage.connection()(true);
    await next.pass(MAIL_WAIT);
    await next.pass(0);
    expect(next.read).toEqual([AGAIN]);
    const last = resumed(saved);
    last.outage.connection()(true);
    await last.pass(MAIL_WAIT);
    await last.pass(0);
    expect(last.read).toEqual([]);
  });

  test("ends on the native path once the mail has stood for its time", async () => {
    const { outage, saved, pass } = sessionIn();
    outage.silent("mail", T0);
    await pass(0);
    const next = resumed(saved);
    next.outage.connection()(true);
    await next.pass(MAIL_WAIT - 1);
    expect(next.read).toEqual([]);
    await next.pass(1);
    expect(next.read).toEqual([AGAIN]);
  });

  test("is saved before its line shows", async () => {
    const saving = Promise.withResolvers<boolean>();
    const read: string[] = [];
    const outage = createSessionOutage({
      clock: new Timeline(T0, 20),
      note: async (text) => read.push(text) > 0,
      save: () => saving.promise,
      told: new Set(),
    });
    outage.silent("presence", T0);
    expect(read).toEqual([]);
    saving.resolve(true);
    for (let turns = 0; turns < 20; turns += 1) await Promise.resolve();
    expect(read).toEqual([SILENCE]);
  });

  test.each<{ readonly fate: string; readonly isHeld: boolean; readonly reads: string[] }>([
    { fate: "holds again", isHeld: true, reads: [movingWords("deployer")] },
    { fate: "has lost", isHeld: false, reads: [] },
  ])("has an end for a role that the session $fate", async ({ isHeld, reads }) => {
    const { outage, saved, pass } = sessionIn();
    outage.roleSilent(ROLE, T0);
    await pass(2 * MINUTE);
    const next = resumed(saved);
    if (isHeld) next.outage.roleHeld(ROLE);
    else next.outage.roleGone(ROLE);
    await next.pass(0);
    expect(next.read).toEqual(reads);
    const last = resumed(saved);
    last.outage.roleHeld(ROLE);
    await last.pass(0);
    expect(last.read).toEqual([]);
  });

  test("owes nothing for a role that was given back while its end was owed", async () => {
    const { outage, saved, pass } = sessionIn();
    outage.roleSilent(ROLE, T0);
    await pass(2 * MINUTE);
    outage.releaseRole(ROLE);
    await pass(0);
    const next = resumed(saved);
    next.outage.roleHeld(ROLE);
    await next.pass(0);
    expect(next.read).toEqual([]);
  });

  test("keeps its end apart from the end of the outage before it", async () => {
    const { outage, outcomes, saved, pass } = sessionIn();
    outage.silent("presence", T0);
    await pass(0);
    const end = Promise.withResolvers<boolean>();
    outcomes.push(end.promise);
    outage.answers("presence");
    outage.silent("presence", T0 + MINUTE);
    await pass(0);
    end.resolve(true);
    await pass(0);
    const next = resumed(saved);
    next.outage.connection()(true);
    await next.pass(MAIL_WAIT);
    await next.pass(0);
    expect(next.read).toEqual([AGAIN]);
  });

  test("says nothing to a session that was told nothing", async () => {
    const { outage, pass } = sessionIn();
    outage.silent("presence", T0);
    await pass(0);
    const other = resumed([]);
    other.outage.connection()(true);
    await other.pass(MAIL_WAIT);
    await other.pass(0);
    expect(other.read).toEqual([]);
  });
});

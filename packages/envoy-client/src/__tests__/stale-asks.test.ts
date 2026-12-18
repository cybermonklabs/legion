import { describe, expect, test } from "bun:test";
import { readdirSync, statSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { OpenAsk, OpenAsksResponse } from "@legion/contracts/dispatch-api";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  DEFAULT_STALE_ASK_SECONDS,
  evaluateStaleAsks,
  openAskAge,
  readStaleAskLedger,
  STALE_ASK_HOURS_VARIABLE,
  STALE_ASK_LEDGER_FILE,
  type StaleAskHost,
  type StaleAskLedger,
  type StaleAskOptions,
  sanitizeAskQuestionHead,
  staleAskThresholdSeconds,
  writeStaleAskLedger,
} from "../stale-asks";

const makeDirectory = temporaryDirectories("stale-asks");

const HOUR_SECONDS = 3_600;
const DAY_MS = 86_400_000;
const AS_OF = "2026-12-04T08:00:00.000Z";
const AS_OF_MS = Date.parse(AS_OF);
const EMPTY: StaleAskLedger = { prompted: {} };

/** An ask id as Dispatch answers one, numbered so a row can name each. */
function askId(n: number): string {
  return `00000000-0000-4000-8000-${String(n).padStart(12, "0")}`;
}

/** An open question ask of the session, `ageHours` old at `AS_OF`, waiting on the person, with
 *  `fields` over it. */
function ask(n: number, ageHours: number, fields: Partial<OpenAsk> = {}): OpenAsk {
  const id = askId(n);
  return {
    id,
    ref: `/issues/DSP-1/asks/${id}`,
    question: `Ship release ${n} on Friday?`,
    kind: "question",
    urgency: "med",
    created_at: new Date(AS_OF_MS - ageHours * HOUR_SECONDS * 1000).toISOString(),
    age_seconds: ageHours * HOUR_SECONDS,
    priority: null,
    priority_from: null,
    resolved_priority: null,
    owner: { issue: { key: "DSP-1", title: "Ship the reminder", assignee: null } },
    human_replied: false,
    last_reply: null,
    waiting_on: "human",
    waiting_on_person: "person@example.org",
    ...fields,
  };
}

/** An approval request that waits on the person. */
function approval(n: number, ageHours: number, fields: Partial<OpenAsk> = {}): OpenAsk {
  return ask(n, ageHours, {
    kind: "approval",
    question: `Approve spec.md at version ${n}?`,
    ...fields,
  });
}

/** An ask a person replied to, so it waits on the agent. */
const personReplied: Partial<OpenAsk> = {
  waiting_on: "agent",
  human_replied: true,
  last_reply: { author: { kind: "user", id: "person" }, created_at: AS_OF },
};

function snapshot(asks: readonly OpenAsk[] | null, asOf = AS_OF): OpenAsksResponse {
  const listed = asks ?? [];
  return {
    as_of: asOf,
    asks: asks === null ? null : [...asks],
    count: listed.length,
    opened_since: false,
    session_id: "session-1",
    waiting_on_agent: listed.filter((each) => each.waiting_on === "agent").length,
    waiting_on_human: listed.filter((each) => each.waiting_on === "human").length,
  };
}

function options(fields: Partial<StaleAskOptions> = {}): StaleAskOptions {
  return {
    thresholdSeconds: DEFAULT_STALE_ASK_SECONDS,
    linkBase: undefined,
    nowMs: AS_OF_MS,
    host: "omp",
    ...fields,
  };
}

/** The prompt of an evaluation that must prompt. */
function promptOf(asks: readonly OpenAsk[], fields: Partial<StaleAskOptions> = {}): string {
  const { prompt } = evaluateStaleAsks(snapshot(asks), EMPTY, options(fields));
  if (prompt === null) throw new Error("expected a prompt, got none");
  return prompt;
}

/** The words the REPLY block alone prints. */
const REPLY_INSTRUCTION = "Answer that reply in the same thread first";

/** A surrogate with no partner beside it: what makes a string ill formed. */
const UNPAIRED_SURROGATE = /[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/;

describe("staleAskThresholdSeconds", () => {
  const rows: readonly (readonly [string | undefined, number])[] = [
    [undefined, 86_400],
    ["", 86_400],
    ["   ", 86_400],
    ["0", 0],
    [" 0 ", 0],
    ["0.0", 0],
    ["2", 7_200],
    ["0.0001", 1],
    ["-3", 86_400],
    ["abc", 86_400],
    ["Infinity", 86_400],
    ["NaN", 86_400],
    ["1e308", 86_400],
  ];
  for (const [value, expected] of rows) {
    test(`${value === undefined ? "unset" : JSON.stringify(value)} reads as ${expected}`, () => {
      const env = value === undefined ? {} : { [STALE_ASK_HOURS_VARIABLE]: value };
      expect(staleAskThresholdSeconds(env)).toBe(expected);
    });
  }
});

describe("sanitizeAskQuestionHead", () => {
  test("a line separator ends the head", () => {
    expect(sanitizeAskQuestionHead("first\r\nsecond")).toBe("first");
    expect(sanitizeAskQuestionHead("first\rsecond")).toBe("first");
    expect(sanitizeAskQuestionHead("first\nsecond")).toBe("first");
    expect(sanitizeAskQuestionHead("first\u0085second")).toBe("first");
    expect(sanitizeAskQuestionHead("first\u2028second")).toBe("first");
    expect(sanitizeAskQuestionHead("first\u2029second")).toBe("first");
  });

  test("every other control becomes one space, and the head is trimmed", () => {
    expect(sanitizeAskQuestionHead("a\tb\u0007c\u009bd")).toBe("a b c d");
    expect(sanitizeAskQuestionHead("\t  padded  \u0007")).toBe("padded");
  });

  test("a head over the bound keeps one character less and an ellipsis", () => {
    const head = "x".repeat(130);
    expect(sanitizeAskQuestionHead(head)).toBe(`${"x".repeat(119)}…`);
    expect(sanitizeAskQuestionHead(head)).toHaveLength(120);
    expect(sanitizeAskQuestionHead("x".repeat(120))).toBe("x".repeat(120));
    expect(sanitizeAskQuestionHead(head, 80)).toBe(`${"x".repeat(79)}…`);
  });

  test("an emoji across the cut goes whole, so the head stays well formed", () => {
    const head = sanitizeAskQuestionHead(`${"a".repeat(118)}🚀 launch`);
    expect(UNPAIRED_SURROGATE.test(head)).toBe(false);
    expect(head.length).toBeLessThanOrEqual(120);
    expect(head.endsWith("…")).toBe(true);
    expect(head).toBe(`${"a".repeat(118)}…`);
  });

  test("an emoji at the 80-unit cut of an owner's title leaves the prompt well formed", () => {
    // "DSP-1: " and 71 letters put the emoji's high half at the 79th unit, the last the cut keeps.
    const title = `${"t".repeat(71)}🚀 launch`;
    const prompt = promptOf([
      ask(1, 25, { owner: { issue: { key: "DSP-1", title, assignee: null } } }),
    ]);
    expect(UNPAIRED_SURROGATE.test(prompt)).toBe(false);
    expect(prompt).toContain(` · DSP-1: ${"t".repeat(71)}… · `);
  });

  test("an emoji wholly before the cut is kept whole", () => {
    expect(sanitizeAskQuestionHead(`${"a".repeat(117)}🚀 launch`)).toBe(`${"a".repeat(117)}🚀…`);
  });
});

describe("which asks are due", () => {
  test("a question 25 hours old with no stamp is named with its age and id", () => {
    const old = ask(1, 25);
    const result = evaluateStaleAsks(snapshot([old]), EMPTY, options());
    expect(result.prompt).toContain(openAskAge(25 * HOUR_SECONDS));
    expect(result.prompt).toContain("1d 1h");
    expect(result.prompt).toContain(old.id);
    expect(result.prompt).toContain(`dispatch://DSP-1/ask/${old.id}`);
    expect(result.displayedDue).toEqual([old.id]);
    expect(result.nextLedger).toEqual({ prompted: { [old.id]: AS_OF } });
  });

  test("a question 23 hours old alone prompts nothing", () => {
    const result = evaluateStaleAsks(snapshot([ask(1, 23)]), EMPTY, options());
    expect(result).toEqual({ prompt: null, nextLedger: EMPTY, displayedDue: [] });
  });

  test("an ask exactly the threshold old is due, and asks of one age list by id", () => {
    const result = evaluateStaleAsks(
      snapshot([ask(2, 24), ask(1, 24), ask(3, 24, { age_seconds: 24 * HOUR_SECONDS - 1 })]),
      EMPTY,
      options()
    );
    expect(result.displayedDue).toEqual([askId(1), askId(2)]);
  });

  test("a threshold of 0 makes nothing due", () => {
    const result = evaluateStaleAsks(
      snapshot([ask(1, 500)]),
      EMPTY,
      options({ thresholdSeconds: 0 })
    );
    expect(result.prompt).toBeNull();
    expect(result.displayedDue).toEqual([]);
  });

  test("a snapshot with no asks prompts nothing", () => {
    expect(evaluateStaleAsks(snapshot(null), EMPTY, options()).prompt).toBeNull();
  });

  test("a stamp that does not parse is no cooldown", () => {
    const old = ask(1, 25);
    const result = evaluateStaleAsks(
      snapshot([old]),
      { prompted: { [old.id]: "yesterday" } },
      options()
    );
    expect(result.displayedDue).toEqual([old.id]);
    expect(result.nextLedger.prompted[old.id]).toBe(AS_OF);
  });
});

describe("the instructions follow each due ask's case", () => {
  test("a due question prints the rewrite and the close", () => {
    const prompt = promptOf([ask(1, 25)]);
    expect(prompt).toContain("[QUESTION]");
    expect(prompt).toContain("dispatch edit-ask --ask <id>");
    expect(prompt).toContain("dispatch resolve-ask --ask <id> --kind resolved|retracted");
    expect(prompt).not.toContain("[APPROVAL]");
    expect(prompt).not.toContain(REPLY_INSTRUCTION);
  });

  for (const host of ["omp", "codex"] as const satisfies readonly StaleAskHost[]) {
    test(`a due set of approvals alone never names edit-ask (${host})`, () => {
      const prompt = promptOf(
        [
          approval(1, 30),
          approval(2, 28, { waiting_on: "agent" }),
          approval(3, 26, personReplied),
          ask(4, 2),
        ],
        { host }
      );
      expect(prompt).toContain("[APPROVAL]");
      expect(prompt).toContain("[MOVED]");
      expect(prompt).toContain("[REPLY]");
      expect(prompt).toContain("dispatch request-approval");
      expect(prompt).not.toContain("edit-ask");
    });
  }

  const movedRows: readonly (readonly [string, Partial<OpenAsk>])[] = [
    ["no reply at all", { waiting_on: "agent", human_replied: false, last_reply: null }],
    [
      "a reply the session wrote",
      {
        waiting_on: "agent",
        human_replied: false,
        last_reply: { author: { kind: "session", id: "session-1" }, created_at: AS_OF },
      },
    ],
    [
      "an older person's reply, the newest by the session",
      {
        waiting_on: "agent",
        human_replied: true,
        last_reply: { author: { kind: "session", id: "session-1" }, created_at: AS_OF },
      },
    ],
  ];
  for (const [name, fields] of movedRows) {
    test(`a moved approval with ${name} is handed back by request-approval, not by a reply`, () => {
      const prompt = promptOf([approval(1, 25, fields)]);
      expect(prompt).toContain("[MOVED, APPROVAL]");
      expect(prompt).toContain("A reply in its thread does not hand it back");
      expect(prompt).toContain("dispatch request-approval");
      expect(prompt).not.toContain("[REPLY]");
      expect(prompt).not.toContain(REPLY_INSTRUCTION);
      expect(prompt).not.toContain("--reply-to-ask");
    });
  }

  test("a person's reply to a question is answered in its thread first", () => {
    const prompt = promptOf([ask(1, 25, personReplied)]);
    expect(prompt).toContain("[REPLY, QUESTION]");
    expect(prompt).toContain(REPLY_INSTRUCTION);
    expect(prompt).toContain("dispatch comment --issue <KEY> --reply-to-ask <id> --body");
    expect(prompt).toContain("[QUESTION]");
  });

  test("a person's reply to an approval request is a reply, not a moved request", () => {
    const prompt = promptOf([approval(1, 25, personReplied)]);
    expect(prompt).toContain("[REPLY, APPROVAL]");
    expect(prompt).toContain(REPLY_INSTRUCTION);
    expect(prompt).not.toContain("[MOVED]");
  });

  test("a block stands only for a due ask it lists: a young approval adds none", () => {
    const prompt = promptOf([ask(1, 25), approval(2, 3, { waiting_on: "agent" })]);
    expect(prompt).toContain(askId(2));
    expect(prompt).not.toContain("[APPROVAL]");
    expect(prompt).not.toContain("[MOVED]");
  });

  test("the closing names the threshold's age and the session's own asks", () => {
    const prompt = promptOf([ask(1, 3)], { thresholdSeconds: 2 * HOUR_SECONDS });
    expect(prompt).toContain("named here again only after another 2h");
    expect(prompt).toContain("only the asks this session authored");
  });
});

describe("the host's note", () => {
  test("codex is told to run Dispatch through the envoy MCP server's dispatch tool", () => {
    const prompt = promptOf([ask(1, 25)], { host: "codex" });
    expect(prompt).toContain("the `dispatch` tool of the `envoy` MCP server");
    expect(prompt).toContain('args: ["resolve-ask", "--ask", "<id>"');
  });

  for (const host of ["omp", "claude"] as const satisfies readonly StaleAskHost[]) {
    test(`${host} is told nothing of a tool`, () => {
      const prompt = promptOf([ask(1, 25)], { host });
      expect(prompt).not.toContain("args: [");
      expect(prompt).not.toContain("MCP server");
    });
  }

  test("the overflow line names dispatch open-asks under codex too", () => {
    const asks = Array.from({ length: 21 }, (_, index) => ask(index + 1, 25 + index));
    expect(promptOf(asks, { host: "codex" })).toContain("`dispatch open-asks`");
  });
});

describe("the bounds", () => {
  test("21 due asks list 20, count the youngest and stamp only the 20", () => {
    const asks = Array.from({ length: 21 }, (_, index) => ask(index + 1, 25 + index));
    const youngest = askId(1);
    const result = evaluateStaleAsks(snapshot(asks), EMPTY, options());
    const listed = asks
      .map((each) => each.id)
      .filter((id) => id !== youngest)
      .reverse();
    expect(result.displayedDue).toEqual(listed);
    expect(result.prompt).not.toContain(youngest);
    expect(result.prompt).toContain(
      "+1 more open ask not listed here (1 of them due for a check): run `dispatch open-asks`"
    );
    expect(Object.keys(result.nextLedger.prompted).sort()).toEqual([...listed].sort());
    expect(result.nextLedger.prompted[youngest]).toBeUndefined();
  });

  test("long fields keep the prompt at 8,000 characters with every listed id and instruction", () => {
    const longTitle = "T".repeat(1_000);
    const longQuestion = `${"Q".repeat(1_000)}\n${"second line ".repeat(80)}`;
    const linkBase = `https://${"a".repeat(63)}.${"b".repeat(63)}.${"c".repeat(63)}.example.org/`;
    const asks = Array.from({ length: 25 }, (_, index) =>
      ask(index + 1, 25 + index, {
        question: longQuestion,
        owner: { issue: { key: "DSP-1", title: longTitle, assignee: null } },
      })
    );
    const result = evaluateStaleAsks(snapshot(asks), EMPTY, options({ linkBase }));
    const prompt = result.prompt ?? "";
    expect(prompt.length).toBeLessThanOrEqual(8_000);
    expect(result.displayedDue.length).toBeGreaterThan(0);
    // Fewer than the 20-line bound: the character bound is the one these fields reach.
    expect(result.displayedDue.length).toBeLessThan(20);
    for (const id of result.displayedDue) expect(prompt).toContain(`ask ${id}`);
    expect(prompt).toContain(`${linkBase}issues/DSP-1/asks/${askId(25)}`);
    expect(prompt).toContain("[QUESTION] A question: check whether the facts it rests on");
    expect(prompt).toContain("dispatch resolve-ask --ask <id> --kind resolved|retracted");
    expect(prompt).not.toContain("second line");
    const left = 25 - result.displayedDue.length;
    expect(prompt).toContain(
      `+${left} more open asks not listed here (${left} of them due for a check): run \`dispatch open-asks\``
    );
    expect(Object.keys(result.nextLedger.prompted).sort()).toEqual([...result.displayedDue].sort());
  });

  test("the long fields still fit every instruction block under codex", () => {
    const longTitle = "T".repeat(1_000);
    const linkBase = `https://${"a".repeat(63)}.${"b".repeat(63)}.${"c".repeat(63)}.example.org/`;
    const long = { owner: { issue: { key: "DSP-1", title: longTitle, assignee: null } } };
    const asks = [
      ask(1, 40, { ...long, ...personReplied, question: "Q".repeat(1_000) }),
      approval(2, 39, { ...long, waiting_on: "agent", question: "A".repeat(1_000) }),
      ...Array.from({ length: 23 }, (_, index) =>
        ask(index + 3, 30 - index, { ...long, question: "Q".repeat(1_000) })
      ),
    ];
    const prompt = promptOf(asks, { linkBase, host: "codex" });
    expect(prompt.length).toBeLessThanOrEqual(8_000);
    for (const block of ["[REPLY]", "[MOVED]", "[QUESTION]", "[APPROVAL]"]) {
      expect(prompt).toContain(block);
    }
    expect(prompt).toContain(askId(1));
    expect(prompt).toContain(askId(2));
    expect(prompt).toContain("`dispatch open-asks`");
  });

  test("a link longer than the whole bound leaves no due line, so nothing prompts and nothing is stamped", () => {
    const result = evaluateStaleAsks(
      snapshot([ask(1, 30, { ref: `/issues/DSP-1/asks/${"p".repeat(8_000)}` })]),
      { prompted: { [askId(9)]: AS_OF } },
      options({ linkBase: "https://example.org/" })
    );
    expect(result).toEqual({ prompt: null, nextLedger: { prompted: {} }, displayedDue: [] });
  });
});

describe("the cooldown", () => {
  test("an ask stamped at T is quiet until T plus the threshold, and due again at it", () => {
    const first = evaluateStaleAsks(snapshot([ask(1, 25)]), EMPTY, options());
    expect(first.displayedDue).toEqual([askId(1)]);

    const almost = new Date(AS_OF_MS + DAY_MS - 1_000).toISOString();
    const quiet = evaluateStaleAsks(
      snapshot([ask(1, 49, { age_seconds: 49 * HOUR_SECONDS - 1 })], almost),
      first.nextLedger,
      options({ nowMs: AS_OF_MS + DAY_MS - 1_000 })
    );
    expect(quiet.prompt).toBeNull();
    expect(quiet.nextLedger).toEqual(first.nextLedger);

    const day = new Date(AS_OF_MS + DAY_MS).toISOString();
    const again = evaluateStaleAsks(
      snapshot([ask(1, 49)], day),
      quiet.nextLedger,
      options({ nowMs: AS_OF_MS + DAY_MS })
    );
    expect(again.prompt).toContain("2d 1h");
    expect(again.displayedDue).toEqual([askId(1)]);
    expect(again.nextLedger).toEqual({ prompted: { [askId(1)]: day } });
  });

  test("the cooldown reads the snapshot's as_of, not the host's clock", () => {
    const ledger = { prompted: { [askId(1)]: AS_OF } };
    const result = evaluateStaleAsks(
      snapshot([ask(1, 49)], new Date(AS_OF_MS + DAY_MS - 1_000).toISOString()),
      ledger,
      options({ nowMs: AS_OF_MS + 2 * DAY_MS })
    );
    expect(result.prompt).toBeNull();
  });

  test("an unreadable as_of reads the host's clock, for the stamp and for the cooldown", () => {
    const now = AS_OF_MS + 3 * HOUR_SECONDS * 1000;
    const first = evaluateStaleAsks(
      snapshot([ask(1, 25)], "not a time"),
      EMPTY,
      options({ nowMs: now })
    );
    expect(first.nextLedger).toEqual({ prompted: { [askId(1)]: new Date(now).toISOString() } });

    const quiet = evaluateStaleAsks(
      snapshot([ask(1, 48)], "not a time"),
      first.nextLedger,
      options({ nowMs: now + DAY_MS - 1_000 })
    );
    expect(quiet.prompt).toBeNull();

    const again = evaluateStaleAsks(
      snapshot([ask(1, 49)], "not a time"),
      first.nextLedger,
      options({ nowMs: now + DAY_MS })
    );
    expect(again.displayedDue).toEqual([askId(1)]);
    expect(again.nextLedger.prompted[askId(1)]).toBe(new Date(now + DAY_MS).toISOString());
  });

  test("a second ask due while the first cools down is the only due one, and the only stamp", () => {
    const firstStamp = new Date(AS_OF_MS - 2 * HOUR_SECONDS * 1000).toISOString();
    const ledger = { prompted: { [askId(1)]: firstStamp } };
    const result = evaluateStaleAsks(snapshot([ask(1, 30), ask(2, 25)]), ledger, options());
    expect(result.displayedDue).toEqual([askId(2)]);
    const prompt = result.prompt ?? "";
    const others = prompt.indexOf("Your other open asks, not due now:");
    expect(others).toBeGreaterThan(-1);
    expect(prompt.indexOf(askId(2))).toBeLessThan(others);
    expect(prompt.indexOf(askId(1))).toBeGreaterThan(others);
    expect(prompt).toContain("Of the 2 open asks this session authored, 1 is at least 1d old");
    expect(result.nextLedger).toEqual({ prompted: { [askId(1)]: firstStamp, [askId(2)]: AS_OF } });
  });
});

describe("the ledger keeps only the snapshot's asks", () => {
  const gone = askId(99);

  test("when it prompts", () => {
    const ledger = { prompted: { [gone]: AS_OF } };
    const result = evaluateStaleAsks(snapshot([ask(1, 25)]), ledger, options());
    expect(result.nextLedger).toEqual({ prompted: { [askId(1)]: AS_OF } });
  });

  test("when it prompts nothing", () => {
    const kept = new Date(AS_OF_MS - HOUR_SECONDS * 1000).toISOString();
    const ledger = { prompted: { [gone]: AS_OF, [askId(1)]: kept } };
    const result = evaluateStaleAsks(snapshot([ask(1, 25)]), ledger, options());
    expect(result.prompt).toBeNull();
    expect(result.nextLedger).toEqual({ prompted: { [askId(1)]: kept } });
  });
});

describe("the ledger file", () => {
  test("a write makes its missing directory owner-only, and a read gives the ledger back", () => {
    const dir = join(makeDirectory(), "sessions", "session-1");
    const ledger = { prompted: { [askId(1)]: AS_OF, [askId(2)]: "2026-12-03T08:00:00.000Z" } };
    writeStaleAskLedger(dir, ledger);
    expect(statSync(dir).mode & 0o777).toBe(0o700);
    expect(readStaleAskLedger(dir)).toEqual(ledger);
    expect(readdirSync(dir)).toEqual([STALE_ASK_LEDGER_FILE]);
    writeStaleAskLedger(dir, EMPTY);
    expect(readStaleAskLedger(dir)).toEqual(EMPTY);
    expect(readdirSync(dir).filter((name) => name.endsWith(".tmp"))).toEqual([]);
  });

  test("a missing file reads as an empty ledger", () => {
    expect(readStaleAskLedger(join(makeDirectory(), "absent"))).toEqual(EMPTY);
  });

  const corrupt: readonly (readonly [string, string])[] = [
    ["text that is no JSON", "{ not json"],
    ["an array", "[]"],
    ["null", "null"],
    ["no prompted", "{}"],
    ["a prompted array", '{"prompted": []}'],
    ["a prompted string", '{"prompted": "x"}'],
  ];
  for (const [name, text] of corrupt) {
    test(`a file holding ${name} reads as an empty ledger`, () => {
      const dir = makeDirectory();
      writeFileSync(join(dir, STALE_ASK_LEDGER_FILE), text);
      expect(readStaleAskLedger(dir)).toEqual(EMPTY);
    });
  }

  test("an entry whose time is no string is dropped", () => {
    const dir = makeDirectory();
    writeFileSync(
      join(dir, STALE_ASK_LEDGER_FILE),
      JSON.stringify({ prompted: { a: AS_OF, b: 5, c: null, d: { at: AS_OF } } })
    );
    expect(readStaleAskLedger(dir)).toEqual({ prompted: { a: AS_OF } });
  });
});

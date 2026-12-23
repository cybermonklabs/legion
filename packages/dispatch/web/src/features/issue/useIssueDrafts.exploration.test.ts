import { expect, test } from "bun:test";
import { closeSync, openSync, writeSync } from "node:fs";
import { setImmediate as nextTurn } from "node:timers/promises";
import { cleanup } from "@testing-library/react";

import { Session } from "./issue-drafts-fixture";
import type { IssueUpdateInput } from "./useIssueDrafts";

const alphabet = [
  "typeNew",
  "typeServer",
  "typeOut",
  "typeMore",
  "typeSpace",
  "saveNew",
  "end",
  "hide",
  "escape",
  "land",
  "refuse",
  "otherReader",
  "otherShown",
  "otherOwed",
  "otherOut",
  "otherFieldLands",
] as const;
type EventName = (typeof alphabet)[number];
type OwnTitleEvent = "otherShown" | "otherOwed" | "otherOut";
type Invariant = "I1" | "I2" | "I3" | "I4" | "I5" | "I6" | "I7";

interface Finding {
  invariant: Invariant;
  read: string;
}

interface TitleWrite {
  title: string;
  refused: boolean;
}

const answers: Partial<Record<EventName, true>> = {
  land: true,
  refuse: true,
  otherReader: true,
  otherShown: true,
  otherOwed: true,
  otherOut: true,
  otherFieldLands: true,
};

class Reader {
  readonly session = new Session();
  private chosen: string | null = null;
  private owed: string | null = null;
  private stopped = false;
  private editing = false;
  lastTyped: string | null = null;
  private marked = false;
  private ended = false;
  private readonly discarded = new Set<string>();
  private lastTitleWrite: TitleWrite | null = null;
  private noted: Finding[] = [];
  private typed = 0;
  private others = 0;
  private picks = 0;

  applies(event: EventName): boolean {
    switch (event) {
      case "typeOut":
        return this.session.out?.title !== undefined;
      case "land":
      case "refuse":
        return this.session.out !== null;
      case "otherShown":
      case "otherOwed":
      case "otherOut":
        return this.ownTitles()[event] !== undefined;
      default:
        return true;
    }
  }

  private ownTitles(): Partial<Record<OwnTitleEvent, string>> {
    const { session } = this;
    const titles: Partial<Record<OwnTitleEvent, string>> = {};
    const taken = new Set([session.issue.title.trim()]);
    const candidates: [OwnTitleEvent, string | null][] = [
      ["otherShown", this.shown()],
      ["otherOwed", this.owed],
      ["otherOut", session.out?.title ?? null],
    ];
    for (const [event, title] of candidates) {
      if (title === null || taken.has(title)) continue;
      taken.add(title);
      titles[event] = title;
    }
    return titles;
  }

  play(event: EventName): Finding[] {
    if (event === "saveNew") return [...this.play("typeNew"), ...this.play("end")];
    this.noted = [];
    const sent = this.apply(event);
    const judged = sent.flatMap((write) => this.judge(write));
    return [...this.noted, ...judged, ...this.afterEvent(event)];
  }

  private held(): string {
    const { session } = this;
    return this.lastTyped ?? session.out?.title ?? session.issue.title;
  }

  private shown(): string {
    return this.held().trim();
  }

  private against(): string {
    const { session } = this;
    return (session.out?.title ?? session.issue.title).trim();
  }

  private apply(event: Exclude<EventName, "saveNew">): IssueUpdateInput[] {
    const { session } = this;
    switch (event) {
      case "typeNew":
        this.typed += 1;
        return this.type(`t${this.typed}`);
      case "typeServer":
        return this.type(session.issue.title);
      case "typeOut":
        return this.type(session.out?.title ?? "");
      case "typeMore":
        return this.type(`${this.shown()}x`);
      case "typeSpace":
        return this.type(`${this.shown()} `);
      case "end":
        this.checkField();
        this.choose();
        this.editing = false;
        return session.end();
      case "hide": {
        this.checkField();
        const shown = this.shown();
        if (shown !== "" && shown !== this.against()) this.choose();
        return session.hide();
      }
      case "escape": {
        const before = session.drafts.title.trim();
        this.chosen = null;
        this.owed = null;
        this.editing = false;
        this.putBack();
        const sent = session.escape();
        if (session.drafts.title.trim() !== before) this.discarded.add(before);
        return sent;
      }
      case "land": {
        this.stopped = false;
        const landed = session.out?.title;
        if (landed !== undefined) this.settle(landed, this.lastTyped === landed);
        return session.land();
      }
      case "refuse":
        this.stopped = true;
        if (session.out?.title !== undefined) {
          if (this.lastTitleWrite !== null) this.lastTitleWrite.refused = true;
          this.settle(session.issue.title.trim(), false);
        }
        return session.refuse();
      case "otherReader":
        this.others += 1;
        return session.otherReader(`o${this.others}`);
      case "otherShown":
      case "otherOwed":
      case "otherOut": {
        const title = this.ownTitles()[event];
        if (title === undefined) throw new Error(`${event} played where it does not apply`);
        return session.otherReader(title);
      }
      case "otherFieldLands":
        this.picks += 1;
        return session.otherFieldLands(`p${this.picks}`);
    }
  }

  private type(value: string): IssueUpdateInput[] {
    const { session } = this;
    if (this.owed === null && value === this.against()) {
      this.putBack();
    } else {
      this.lastTyped = value;
      this.marked = true;
      this.ended = false;
    }
    this.editing = true;
    this.discarded.delete(value.trim());
    return session.type(value);
  }

  private settle(title: string, landedWithIt: boolean): void {
    if (this.owed === title) this.owed = null;
    if (landedWithIt) this.marked = false;
    const handedBack = this.owed === null && this.shown() === title && (landedWithIt || this.ended);
    if (handedBack) {
      this.lastTyped = null;
      this.marked = false;
      this.ended = false;
    }
  }

  private checkField(): void {
    const left = this.held();
    const draft = this.session.drafts.title;
    if (draft === left) return;
    const read = `the field holds ${JSON.stringify(draft)} where the reader left ${JSON.stringify(left)}`;
    this.noted.push({ invariant: "I7", read });
  }

  private choose(): void {
    const shown = this.shown();
    this.chosen = shown !== "" && shown !== this.against() ? shown : null;
    this.owed = this.chosen;
    this.stopped = false;
    if (this.chosen !== null) {
      this.lastTyped = this.chosen;
      this.ended = true;
    } else if (shown !== "") {
      this.putBack();
    }
  }

  private putBack(): void {
    this.lastTyped = this.session.out?.title ?? null;
    this.marked = false;
    this.ended = this.lastTyped !== null;
  }

  private judge(input: IssueUpdateInput): Finding[] {
    const { title } = input;
    if (title === undefined) return [];
    const findings: Finding[] = [];
    const quoted = JSON.stringify(title);
    if (title !== this.chosen) {
      const choice = this.chosen === null ? "none" : JSON.stringify(this.chosen);
      const read = `sent ${quoted} while the reader's last ended choice was ${choice}`;
      findings.push({ invariant: "I1", read });
    }
    if (this.discarded.has(title)) {
      findings.push({ invariant: "I2", read: `sent ${quoted}, which an escape had put away` });
    }
    const previous = this.lastTitleWrite;
    const against = this.session.issue.title.trim();
    if (previous !== null && previous.title === title && !previous.refused && against === title) {
      findings.push({ invariant: "I3", read: `sent ${quoted} twice in a row` });
    }
    this.chosen = null;
    if (title === this.owed) this.owed = null;
    this.lastTitleWrite = { title, refused: false };
    return findings;
  }

  private afterEvent(event: EventName): Finding[] {
    const { session } = this;
    const findings: Finding[] = [];
    const draft = session.drafts.title;
    const typed = this.lastTyped;
    if (this.editing && this.marked && typed !== null && answers[event] && draft !== typed) {
      const read = `the open editor holds ${JSON.stringify(draft)} where the reader typed ${JSON.stringify(typed)}`;
      findings.push({ invariant: "I6", read });
    }
    if (this.owed === this.against()) this.owed = null;
    if (this.owed === null) return findings;
    const owed = JSON.stringify(this.owed);
    if (!session.drafts.titleQueued && draft.trim() !== this.owed) {
      findings.push({ invariant: "I5", read: `dropped ${owed}, a choice not yet sent` });
    } else if (session.out === null && !this.stopped) {
      findings.push({ invariant: "I5", read: `${owed}, a choice not yet sent, waits on nothing` });
    }
    return findings;
  }
}

interface Violation extends Finding {
  sequence: string;
  length: number;
}

interface Broken {
  sequences: number;
  shortest: Violation[];
}

const printed = 5;

function keepShortest(shortest: Violation[], violation: Violation): void {
  let at = shortest.length;
  while (at > 0 && shortest[at - 1].length > violation.length) at -= 1;
  if (at === printed) return;
  shortest.splice(at, 0, violation);
  if (shortest.length > printed) shortest.pop();
}

interface TraceLine {
  sequence: string;
  sent: string[];
  title: string;
  violates: Invariant[];
}

function atRest(reader: Reader): Finding[] {
  const { session } = reader;
  const title = session.drafts.title.trim();
  const server = session.issue.title.trim();
  const chosen = reader.lastTyped?.trim() ?? null;
  if (title === server || title === chosen) return [];
  const typed = chosen === null ? "nothing" : JSON.stringify(chosen);
  return [
    {
      invariant: "I4",
      read: `at rest the field shows ${JSON.stringify(title)}, the issue holds ${JSON.stringify(server)}, the reader chose ${typed}`,
    },
  ];
}

const longest = 5;

const sequencesPerTurn = 100;

interface Exploration {
  broken: Map<Invariant, Broken>;
  judged: number;
}

async function explore(): Promise<Exploration> {
  const broken = new Map<Invariant, Broken>();
  let judged = 0;
  const tracePath = process.env.DRAFTS_TRACE;
  const trace = tracePath ? openSync(tracePath, "w") : null;
  const path: { options: EventName[]; index: number }[] = [];
  let firstNew = 0;
  let played = 0;
  try {
    for (;;) {
      const reader = new Reader();
      const { session } = reader;
      const events: EventName[] = [];
      try {
        for (let depth = 0; depth < longest; depth += 1) {
          if (depth === path.length) {
            path.push({ options: alphabet.filter((event) => reader.applies(event)), index: 0 });
          }
          const choice = path[depth];
          const event = choice.options[choice.index];
          events.push(event);
          const sequence = events.join(" ");
          const findings = reader.play(event);
          if (depth < firstNew) continue;
          judged += 1;
          if (session.out === null) findings.push(...atRest(reader));
          if (trace !== null) {
            const line: TraceLine = {
              sequence,
              sent: session.titlesSent(),
              title: session.drafts.title,
              violates: findings.map((finding) => finding.invariant),
            };
            writeSync(trace, `${JSON.stringify(line)}\n`);
          }
          const brokenHere = new Set<Invariant>();
          for (const finding of findings) {
            let check = broken.get(finding.invariant);
            if (check === undefined) {
              check = { sequences: 0, shortest: [] };
              broken.set(finding.invariant, check);
            }
            if (!brokenHere.has(finding.invariant)) {
              brokenHere.add(finding.invariant);
              check.sequences += 1;
            }
            keepShortest(check.shortest, { ...finding, sequence, length: events.length });
          }
        }
      } finally {
        cleanup();
      }
      played += 1;
      if (played % sequencesPerTurn === 0) {
        performance.clearMeasures();
        await nextTurn();
      }
      let last = path.at(-1);
      while (last !== undefined && last.index + 1 >= last.options.length) {
        path.pop();
        last = path.at(-1);
      }
      if (last === undefined) break;
      last.index += 1;
      firstNew = path.length - 1;
    }
  } finally {
    if (trace !== null) closeSync(trace);
  }
  return { broken, judged };
}

let explored: Promise<Exploration> | undefined;
function exploration(): Promise<Exploration> {
  explored ??= explore();
  return explored;
}
const explorationTimeout = 1_100_000;

const invariants: [Invariant, string][] = [
  ["I1", "nothing is sent but the reader's last ended choice"],
  ["I2", "a discarded value is never sent later"],
  [
    "I3",
    "no value is sent twice in a row, unless the first was refused or the issue's title had moved off it",
  ],
  ["I4", "at rest the field shows the server's value or the reader's unsent choice"],
  ["I5", "a choice the reader ended is sent"],
  [
    "I6",
    "text the reader typed in an open editor, differing from the title it was judged against at its last keystroke or typed while a title was queued, and not yet seen land, is never replaced by a value they did not type",
  ],
  ["I7", "at the end of an edit the field holds what the reader left in it"],
];

for (const [invariant, statement] of invariants) {
  test(
    `every sequence of one to five events keeps ${invariant}: ${statement}`,
    async () => {
      const broken = (await exploration()).broken.get(invariant) ?? {
        sequences: 0,
        shortest: [],
      };
      expect({
        sequences: broken.sequences,
        shortest: broken.shortest.map((v) => `${v.sequence}: ${v.invariant} ${v.read}`),
      }).toEqual({ sequences: 0, shortest: [] });
    },
    explorationTimeout
  );
}

test(
  "the sweep judges every sequence of one to five events once: 186,538",
  async () => {
    expect((await exploration()).judged).toBe(186_538);
  },
  explorationTimeout
);

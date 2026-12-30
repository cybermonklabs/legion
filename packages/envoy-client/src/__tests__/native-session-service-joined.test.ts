import { expect, test } from "bun:test";
import type { SessionMailPageGap } from "@legion/contracts/envoy-native";
import { SESSION, START } from "../../test/native/session-mail/bench";
import { hasRoom, noteGap } from "../../test/native/session-mail/gaps";

const OTHER = "01a2a80a-e8ad-7241-9081-1218b905fe01";

const gapOf = (gap_id: string, change: Partial<SessionMailPageGap> = {}): SessionMailPageGap => ({
  gap_id,
  kind: "lost",
  session: SESSION,
  mailbox_id: "mailbox-1",
  since: START,
  ...change,
});

/** @internal As many gaps as the record still lacks to be full. No two of them can become one. */
const fill = (count: number) =>
  Array.from({ length: count }, (_, index) =>
    gapOf(`fill-${index}`, { mailbox_id: `mailbox-${index + 10}` })
  );

interface Row {
  readonly name: string;
  readonly gaps: SessionMailPageGap[];
  readonly next: SessionMailPageGap;
  readonly wants: string[];
}

const wentTo = { kind: "went_to" } as const;
const second = { mailbox_id: "mailbox-2" } as const;

const ROWS: readonly Row[] = [
  {
    name: "the new one and the newest earlier one of its mailbox",
    gaps: [gapOf("a"), gapOf("b"), ...fill(30)],
    next: gapOf("c"),
    wants: ["a", ...fill(30).map(({ gap_id }) => gap_id), "b+c"],
  },
  {
    name: "two older ones where the new one can't be joined, in the place of the later one",
    gaps: [gapOf("a"), ...fill(10), gapOf("b"), ...fill(20).map((gap) => ({ ...gap, ...wentTo }))],
    next: gapOf("c", second),
    wants: [
      ...fill(10).map(({ gap_id }) => gap_id),
      "a+b",
      ...fill(20).map(({ gap_id }) => gap_id),
      "c",
    ],
  },
  {
    name: "the pair with the later gap of all, though a `went_to` of another mailbox came after it",
    gaps: [gapOf("a"), gapOf("b"), gapOf("c", second), gapOf("d", second), ...fill(28)],
    next: gapOf("e", wentTo),
    wants: ["a", "b", "c+d", ...fill(28).map(({ gap_id }) => gap_id), "e"],
  },
  {
    name: "two of one session, and not one of each of two sessions in one mailbox",
    gaps: [gapOf("a"), gapOf("b"), gapOf("c", { session: OTHER }), ...fill(29)],
    next: gapOf("d", { ...second, session: OTHER }),
    wants: ["a+b", "c", ...fill(29).map(({ gap_id }) => gap_id), "d"],
  },
];

test.each(ROWS)("a 33rd gap makes one of two: $name", ({ gaps, next, wants }) => {
  const record = { gaps };
  expect(hasRoom(record, next)).toBe(true);
  const parts = new Map([...gaps, next].map((gap) => [gap.gap_id, gap]));
  const noted = noteGap(record, next, () => "joined");
  const gone = [...parts.keys()].filter((id) => !record.gaps.some(({ gap_id }) => gap_id === id));
  expect(record.gaps.map(({ gap_id }) => (gap_id === "joined" ? gone.join("+") : gap_id))).toEqual(
    wants
  );
  expect(noted.gap_id).toBe(gone.includes(next.gap_id) ? "joined" : next.gap_id);
});

test("a full record has no room where no two gaps are of one session and one mailbox", () => {
  const gaps = [gapOf("a"), gapOf("b", { session: OTHER }), ...fill(30)];
  expect(hasRoom({ gaps }, gapOf("c", second))).toBe(false);
  expect(hasRoom({ gaps }, gapOf("c", wentTo))).toBe(false);
  expect(hasRoom({ gaps }, gapOf("c"))).toBe(true);
});

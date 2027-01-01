import { expect, test } from "bun:test";

import { Asked } from "./referenced-by-model-asked-fixture";

interface Moment {
  readonly first: number | undefined;
  readonly open: boolean;
  readonly out: boolean;
  readonly retry: boolean;
}

type Line = readonly [event: string, changed: Partial<Moment>, sent?: string];

const TWENTY = Array.from({ length: 20 }, (_, index) => index);

function read(name: string) {
  const [, kind, offset, seq] = /^(page|count)(?:@(\d+))?#(\d+)$/.exec(name) ?? [];
  if (kind !== "page" && kind !== "count") throw new Error(`no read is named ${name}`);
  return {
    kind,
    offset: offset === undefined ? undefined : Number(offset),
    outcome: "pending",
    seq: Number(seq),
  } as const;
}

function seen(moment: Moment, sent: readonly string[]) {
  const { first, open, out, retry } = moment;
  return {
    observed: { open, window: 20, ...(retry ? { retry: {} } : {}) },
    pages: first === undefined ? undefined : { follows: true, rows: TWENTY, seqs: [first] },
    pending: out ? [{ kind: "page" } as const] : [],
    sent: sent.map(read),
  };
}

function broken(lines: readonly Line[]): string[] {
  const asked = new Asked();
  const sent = ["page@0#1", "count#2"];
  let moment: Moment = { first: 1, open: true, out: false, retry: false };
  const found: string[] = [];
  for (const [event, changed, next] of lines) {
    const before = seen(moment, sent);
    moment = { ...moment, ...changed };
    if (next !== undefined) sent.push(...next.split(", "));
    const [kind = "", name] = event.split(" ");
    const step = name === undefined ? { kind } : { kind, seq: read(name).seq };
    const fault = asked.after(step, before, seen(moment, sent));
    if (fault !== undefined) found.push(`${event}: ${fault.check}`);
  }
  return found;
}

const FAILED_REFRESH: readonly Line[] = [
  ["press", { out: true }, "page@20#3"],
  ["fail page@20#3", { out: false, retry: true }],
  ["close", { open: false, retry: false }],
  ["evict", { first: undefined }],
  ["open", { open: true, out: true, retry: true }, "page@0#4, count#5"],
  ["answer page@0#4", { first: 4, retry: false }, "page@20#6"],
  ["edit", {}, "page@0#7"],
  ["close", { open: false }],
  ["fail page@0#7", { out: false }],
  ["open", { open: true, out: true, retry: true }, "page@0#8"],
  ["fail page@0#8", { out: false }],
  ["retry", { out: true }, "page@0#9"],
  ["answer count#5", {}, "count#10"],
];

const JOINED_OPEN: readonly Line[] = [
  ["close", { open: false }],
  ["add-first", {}],
  ["open", { open: true, out: true }, "page@0#3, count#4"],
  ["press", {}],
];

test("a list that forgets how far a failed refresh was to read is found when its Retry stops at 20 of the 40 rows", () => {
  const answered = "answer page@0#9";
  expect(broken([...FAILED_REFRESH, [answered, { first: 9, retry: false }, "page@20#11"]])).toEqual(
    []
  );
  expect(broken([...FAILED_REFRESH, [answered, { first: 9, out: false, retry: false }]])).toEqual([
    `${answered}: waits`,
  ]);
});

test("a list that forgets a press which joined an open's read is found when that read fails and no Retry stands", () => {
  const failed = "fail page@0#3";
  expect(broken([...JOINED_OPEN, [failed, { out: false, retry: true }]])).toEqual([]);
  expect(broken([...JOINED_OPEN, [failed, { out: false }]])).toEqual([`${failed}: waits`]);
});

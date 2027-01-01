import { expect, test } from "bun:test";
import { act, render } from "@testing-library/react";
import { type ReactNode, Suspense, use, useEffect, useLayoutEffect } from "react";

import { DrawnRecordCommit, DrawnRecords, useDrawnRecord } from "./drawn-records";
import type { PlacedRow } from "./selection-place";

interface Row {
  readonly kind: "ask";
  readonly id: string;
}

const placed = (...ids: string[]): readonly PlacedRow<Row>[] =>
  ids.map((id) => ({ group: "human", row: { id, kind: "ask" }, section: "human" }));

const ids = (rows: readonly PlacedRow<Row>[]): string => rows.map(({ row }) => row.id).join(",");

/** Reads nothing until its promise settles, so the render that draws it is thrown away. */
function Waits({ until }: { until: Promise<void> | undefined }): ReactNode {
  if (until !== undefined) use(until);
  return null;
}

/** A list as ListPane draws one: it reads the record of its last commit in render, draws `rows`,
 *  has its commit write them, reads that commit's record in a layout effect, and publishes. */
function List({
  records,
  rows,
  until,
  onRender,
  onLayout,
}: {
  records: DrawnRecords<Row>;
  rows: readonly PlacedRow<Row>[];
  until?: Promise<void>;
  onRender: (drawnBefore: string) => void;
  onLayout: (committed: string) => void;
}): ReactNode {
  const drawnBefore = useDrawnRecord(records);
  onRender(ids(drawnBefore.presented));
  useLayoutEffect(() => {
    onLayout(ids(records.committed().presented));
  });
  useEffect(() => {
    records.publish();
  });
  return (
    <>
      <DrawnRecordCommit records={records} write={() => ({ presented: rows })} />
      <Waits until={until} />
    </>
  );
}

test("a list's render reads the rows its last commit drew, and the effects of a commit read the rows that commit draws", () => {
  const records = new DrawnRecords<Row>();
  const renders: string[] = [];
  const layouts: string[] = [];
  const list = (rows: readonly PlacedRow<Row>[]) => (
    <List
      records={records}
      rows={rows}
      onRender={(drawn) => renders.push(drawn)}
      onLayout={(committed) => layouts.push(committed)}
    />
  );
  const { rerender, unmount } = render(list(placed("a", "b")));
  try {
    rerender(list(placed("b", "c")));
    rerender(list(placed("c")));
    expect(renders).toEqual(["", "a,b", "b,c"]);
    expect(layouts).toEqual(["a,b", "b,c", "c"]);
  } finally {
    unmount();
  }
});

test("rows a render draws that never commit - the render waits on a read and is thrown away - leave the record of the last commit", async () => {
  const records = new DrawnRecords<Row>();
  const renders: string[] = [];
  const list = (rows: readonly PlacedRow<Row>[], until?: Promise<void>) => (
    <Suspense fallback={null}>
      <List
        records={records}
        rows={rows}
        until={until}
        onRender={(drawn) => renders.push(drawn)}
        onLayout={() => undefined}
      />
    </Suspense>
  );
  const { rerender, unmount } = render(list(placed("a")));
  try {
    const { promise: read, resolve: settle } = Promise.withResolvers<void>();
    await act(async () => {
      rerender(list(placed("a", "b"), read));
    });
    expect(ids(records.committed().presented)).toBe("a");
    await act(async () => {
      settle();
      await read;
    });
    expect(ids(records.committed().presented)).toBe("a,b");
    rerender(list(placed("b")));
    expect(renders.at(-1)).toBe("a,b");
  } finally {
    unmount();
  }
});

test("a commit that draws the rows and bands the last one drew leaves the record a render reads as it was", () => {
  const records = new DrawnRecords<Row>();
  const rows = placed("a", "b");
  const bands = {
    headings: [{ key: "human", label: "Waiting on you" }],
    layout: "turn",
    query: "/",
  };
  records.commit({ bands, presented: rows });
  records.publish();
  const drawn = records.snapshot();
  records.commit({ bands: { ...bands, headings: [...bands.headings] }, presented: [...rows] });
  records.publish();
  expect(records.snapshot()).toBe(drawn);
  records.commit({ bands: { ...bands, layout: "priority" }, presented: [...rows] });
  records.publish();
  expect(records.snapshot()).not.toBe(drawn);
  expect(records.snapshot().bands.layout).toBe("priority");
});

/** A list that reads the marks of its page's writes its last commit's record holds, in render,
 *  and publishes as ListPane does. */
function MarksList({
  records,
  onRender,
}: {
  records: DrawnRecords<Row>;
  onRender: (marks: string) => void;
}): ReactNode {
  const drawnBefore = useDrawnRecord(records);
  onRender([...drawnBefore.writtenHere.keys()].join(","));
  useEffect(() => {
    records.publish();
  });
  return null;
}

/** A page as Inbox draws one around its list: it writes a mark of its own into the list's record
 *  in a passive effect, which runs after the list's publish, and publishes again after that. */
function MarkingPage({
  records,
  mark,
  onRender,
}: {
  records: DrawnRecords<Row>;
  mark: string;
  onRender: (marks: string) => void;
}): ReactNode {
  useEffect(() => {
    records.commit({ writtenHere: new Map([[mark, null]]) });
  });
  useEffect(() => {
    records.publish();
  });
  return <MarksList records={records} onRender={onRender} />;
}

test("a mark the page writes in its own effects, after the list has published, is what the list's next render reads", () => {
  const records = new DrawnRecords<Row>();
  const renders: string[] = [];
  const page = (mark: string) => (
    <MarkingPage records={records} mark={mark} onRender={(marks) => renders.push(marks)} />
  );
  const { rerender, unmount } = render(page("a"));
  try {
    rerender(page("b"));
    rerender(page("c"));
    expect(renders).toEqual(["", "a", "b"]);
  } finally {
    unmount();
  }
});

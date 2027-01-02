import { expect, test } from "bun:test";
import { render } from "@testing-library/react";
import type { ReactNode } from "react";
import { Publisher, publishedNames } from "../issue-page/projection-fixture";
import type { PostDeletion } from "./post-marks";
import { ReferenceNamesProvider, useKnownReferences } from "./reference-names";

const KEY = "CORE-1";
const TASK_REF = `dispatch://${KEY}/artifact/plan-md#b-t1`;
const TASK_WORDS = "Draw the tree's names from one read.";

interface Seen {
  ambiguous?: ReadonlySet<string>;
  deleted?: ReadonlyMap<string, PostDeletion>;
  edited?: ReadonlySet<string>;
  names?: ReadonlyMap<string, string>;
}

function Reader({ seen }: { readonly seen: Seen }): ReactNode {
  const known = useKnownReferences();
  seen.ambiguous = known.ambiguous;
  seen.deleted = known.deleted;
  seen.edited = known.edited;
  seen.names = known.names;
  return null;
}

test("one publisher leaving keeps the names and ambiguous references another published", () => {
  const shared = `dispatch://${KEY}/comment/c0ffee00`;
  const other = "dispatch://CORE-7";
  const pageAmbiguous = `dispatch://${KEY}/comment/c0b271c7`;
  const sheetAmbiguous = `dispatch://${KEY}/ask/a5`;
  const page = {
    ambiguous: new Set([pageAmbiguous]),
    cited: new Map([[shared, { author: { id: "alice", kind: "user" } }]]),
    names: new Map([
      [TASK_REF, TASK_WORDS],
      [shared, "Hold the deploy."],
    ]),
  };
  const sheet = {
    ambiguous: new Set([sheetAmbiguous]),
    cited: new Map([[shared, { author: { id: "bob", kind: "user" } }]]),
    names: new Map([
      [other, "Another issue"],
      [shared, "Hold the deploy until Friday."],
    ]),
  };
  const published = {
    page: publishedNames(page.names, { ambiguous: page.ambiguous, cited: page.cited }),
    sheet: publishedNames(sheet.names, { ambiguous: sheet.ambiguous, cited: sheet.cited }),
  };
  const seen: Seen = {};
  const surfaces = (mounted: { readonly page: boolean; readonly sheet: boolean }) => (
    <ReferenceNamesProvider>
      {mounted.page && <Publisher published={published.page} />}
      {mounted.sheet && <Publisher published={published.sheet} />}
      <Reader seen={seen} />
    </ReferenceNamesProvider>
  );

  const view = render(surfaces({ page: true, sheet: true }));
  expect(seen.names).toEqual(
    new Map([
      [TASK_REF, TASK_WORDS],
      [shared, `${KEY} · comment by bob`],
      [other, "Another issue"],
    ])
  );
  expect(seen.ambiguous).toEqual(new Set([pageAmbiguous, sheetAmbiguous]));
  const { ambiguous, names } = seen;
  view.rerender(surfaces({ page: true, sheet: true }));
  expect(seen.names).toBe(names);
  expect(seen.ambiguous).toBe(ambiguous);

  view.rerender(surfaces({ page: true, sheet: false }));
  expect(seen.names).toEqual(
    new Map([
      [TASK_REF, TASK_WORDS],
      [shared, `${KEY} · comment by alice`],
    ])
  );
  expect(seen.ambiguous).toEqual(page.ambiguous);

  view.rerender(surfaces({ page: false, sheet: false }));
  expect(seen.names).toEqual(new Map());
  expect(seen.ambiguous).toEqual(new Set());
  view.unmount();
});

test("the edited mark a link reads is the one of the publisher whose name stands", () => {
  const deleted = `dispatch://${KEY}/comment/c0ffee00`;
  const edited = `dispatch://${KEY}/comment/c0ffee01`;
  const deletion = { at: "2026-11-05T02:00:00Z", by: { id: "alice", kind: "user" } };
  const page = publishedNames(
    new Map([
      [deleted, "Hold the deploy."],
      [edited, "Ship it."],
    ]),
    { edited: new Set([deleted, edited]) }
  );
  const sheet = publishedNames(new Map([[deleted, ""]]), {
    deleted: new Map([[deleted, deletion]]),
  });
  const seen: Seen = {};
  const surfaces = (mounted: { readonly page: boolean; readonly sheet: boolean }) => (
    <ReferenceNamesProvider>
      {mounted.page && <Publisher published={page} />}
      {mounted.sheet && <Publisher published={sheet} />}
      <Reader seen={seen} />
    </ReferenceNamesProvider>
  );

  const view = render(surfaces({ page: true, sheet: true }));
  expect(seen.names?.get(deleted)).toBe(`${KEY} · comment · Deleted by alice`);
  expect(seen.edited).toEqual(new Set([edited]));

  view.rerender(surfaces({ page: true, sheet: false }));
  expect(seen.names?.get(deleted)).toBe(`${KEY} · comment`);
  expect(seen.edited).toBe(page.edited);

  view.rerender(surfaces({ page: false, sheet: false }));
  expect(seen.edited).toEqual(new Set());
  view.unmount();
});

test("the delete a link reads is the one of the publisher whose name stands", () => {
  const deleted = `dispatch://${KEY}/comment/c0ffee00`;
  const restored = `dispatch://${KEY}/comment/c0ffee01`;
  const deletion = { at: "2026-11-05T02:00:00Z", by: { id: "alice", kind: "user" } };
  const page = publishedNames(
    new Map([
      [deleted, "Hold the deploy."],
      [restored, ""],
    ]),
    { deleted: new Map([[restored, deletion]]) }
  );
  const sheet = publishedNames(
    new Map([
      [deleted, ""],
      [restored, "Ship it."],
    ]),
    { deleted: new Map([[deleted, deletion]]) }
  );
  const seen: Seen = {};
  const surfaces = (mounted: { readonly page: boolean; readonly sheet: boolean }) => (
    <ReferenceNamesProvider>
      {mounted.page && <Publisher published={page} />}
      {mounted.sheet && <Publisher published={sheet} />}
      <Reader seen={seen} />
    </ReferenceNamesProvider>
  );

  const view = render(surfaces({ page: true, sheet: true }));
  expect(seen.names?.get(deleted)).toBe(`${KEY} · comment · Deleted by alice`);
  expect(seen.names?.get(restored)).toBe(`${KEY} · comment`);
  expect(seen.deleted).toEqual(new Map([[deleted, deletion]]));

  view.rerender(surfaces({ page: true, sheet: false }));
  expect(seen.names?.get(deleted)).toBe(`${KEY} · comment`);
  expect(seen.names?.get(restored)).toBe(`${KEY} · comment · Deleted by alice`);
  expect(seen.deleted).toBe(page.deleted);

  view.rerender(surfaces({ page: false, sheet: false }));
  expect(seen.deleted).toEqual(new Map());
  view.unmount();
});

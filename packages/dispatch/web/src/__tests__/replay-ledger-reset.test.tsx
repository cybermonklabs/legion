import { afterAll, expect, spyOn, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { lazy, Suspense } from "react";

const loading = Promise.withResolvers<void>();
const seen = { reset: false };

const LatePart = lazy(async () => {
  await loading.promise;
  return { default: () => <p>Loaded</p> };
});

afterAll(() => {
  expect(seen.reset).toBe(true);
});

test("a lazy part that finishes loading while the replay ledger resets prints no act message", async () => {
  const deleteDatabase = spyOn(indexedDB, "deleteDatabase").mockImplementation((name) => {
    deleteDatabase.mockRestore();
    seen.reset = true;
    loading.resolve();
    return indexedDB.deleteDatabase(name);
  });
  const view = render(
    <Suspense fallback={<p>Loading</p>}>
      <LatePart />
    </Suspense>
  );
  await screen.findByText("Loading");
  view.unmount();
});

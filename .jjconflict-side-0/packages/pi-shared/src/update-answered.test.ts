import { expect, expectTypeOf, test } from "bun:test";
import type { SessionStopEvent } from "./pi-types";
import type * as UpdateAnsweredModule from "./update-answered";
import { clearUpdateAnswered, hasUpdateAnswered, markUpdateAnswered } from "./update-answered";

// `bun test` runs every file in one process and the record is process-wide, so each row clears
// the sessions it marked whatever its assertions did.
test("a mark answers for its own session alone, and a clear drops that session's mark alone", () => {
  try {
    markUpdateAnswered("ses_answered_a");
    expect(hasUpdateAnswered("ses_answered_a")).toBe(true);
    expect(hasUpdateAnswered("ses_answered_b")).toBe(false);

    markUpdateAnswered("ses_answered_b");
    clearUpdateAnswered("ses_answered_a");
    expect(hasUpdateAnswered("ses_answered_a")).toBe(false);
    expect(hasUpdateAnswered("ses_answered_b")).toBe(true);

    // A session's next run clears its mark whether or not it answered, so a clear of a session
    // never marked must leave every other mark as it was.
    clearUpdateAnswered("ses_answered_never");
    expect(hasUpdateAnswered("ses_answered_never")).toBe(false);
    expect(hasUpdateAnswered("ses_answered_b")).toBe(true);
  } finally {
    clearUpdateAnswered("ses_answered_a");
    clearUpdateAnswered("ses_answered_b");
  }
});

// pi-legion marks and pi-envoy reads and clears, and each plugin bundles its own copy of this
// module. Bun loads a module a second time when its specifier carries a query, which stands in for
// the second bundle; the specifier is held in a variable because the type checker resolves a
// literal one as a file and finds none.
test("two copies of the module share one record: a mark through one is seen and cleared through the other", async () => {
  const secondCopy = "./update-answered.ts?copy";
  const copy: typeof UpdateAnsweredModule = await import(secondCopy);
  expect(copy.markUpdateAnswered).not.toBe(markUpdateAnswered);
  try {
    markUpdateAnswered("ses_answered_shared");
    expect(copy.hasUpdateAnswered("ses_answered_shared")).toBe(true);
    copy.clearUpdateAnswered("ses_answered_shared");
    expect(hasUpdateAnswered("ses_answered_shared")).toBe(false);

    copy.markUpdateAnswered("ses_answered_shared");
    expect(hasUpdateAnswered("ses_answered_shared")).toBe(true);
  } finally {
    clearUpdateAnswered("ses_answered_shared");
  }
});

// The turn-end check that reads the mark continues a turn, so it also reads `stop_hook_active` to
// never continue its own continuation; `bun run typecheck` fails this row where the event lacks it.
test("the session_stop event carries stop_hook_active as an optional boolean", () => {
  const event: SessionStopEvent = {
    stop_hook_active: true,
    signal: new AbortController().signal,
  };
  expectTypeOf(event.stop_hook_active).toEqualTypeOf<boolean | undefined>();
  expect(event.stop_hook_active).toBe(true);
});

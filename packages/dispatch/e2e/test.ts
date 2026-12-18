/** The `test` every row of the real-stack browser suite takes: Playwright's own, with the two
 *  things every one of those rows needs put on it once rather than written out in every file.
 *
 *  **The reset runs as an automatic fixture, not as a hook each file copies.** By default a row
 *  of this suite seeds what it reads and must read nothing the row before it left, so it starts
 *  from an emptied database (`resetDatabase`, e2e/reset.ts). That used to be four lines at the
 *  top of every spec file -
 *
 *      test.beforeEach(async () => {
 *        await resetDatabase();
 *      });
 *
 *  - one copy of one hook in each spec file: as many places to read it, and one chance to
 *  forget it in every spec written since. As an automatic fixture it runs by default for every
 *  row of every file that imports this `test`, so a new spec resets by importing from here, and
 *  a row goes without one only where its file overrides the fixture, as one file does (below).
 *  A file whose setup does more than the reset still writes a hook, for that extra work alone.
 *
 *  One file opts out, and only in its own serial group: the three rows of
 *  e2e/conversation-large.e2e.ts read one issue whose seed takes about a minute, so that group
 *  overrides `freshDatabase` with a fixture that resets nothing (`test.use`), and its
 *  `beforeAll` calls `resetDatabase` once before it seeds. Each of those rows still opens a
 *  browser context of its own.
 *
 *  **A block's rows share one seeded state.** Rows that read the same seed take it from the
 *  worker fixture `blockState`, whose value seeds once for each describe block and worker and
 *  gives each row a fresh copy of what the seed left (`blockStates`, e2e/reset.ts):
 *
 *      const corpus: BlockSeed<{ issue: string }> = {
 *        name: "review corpus", params: {}, run: async (api) => ({ issue: (await api.createIssue(…)).key }),
 *      };
 *      test.describe("the review routes", () => {
 *        test.use({ seededByBlock: true });
 *        test("…", async ({ blockState, browser }) => {
 *          const { issue } = await blockState(corpus);
 *          …
 *
 *  A block that declares `seededByBlock` skips the reset, which the copy replaces, and each of its
 *  rows must call `blockState` in its body, where its seed phase is measured: a row of such a block
 *  that never calls it fails, since it would read what the row before it left, and so does a row
 *  that calls it outside such a block, which would pay for the reset and the copy both.
 *
 *  A state that rows of more than one worker read goes in a module beside the spec,
 *  `<name>.seeds.ts`, in its list `runSeeds`. The run seeds each such state once, in one stack,
 *  before the first row, and every stack holds a copy of it (e2e/run-block-states.ts); `blockState`
 *  then gives each row of every worker a fresh copy and seeds nothing.
 *
 *  **The sign-in is the default context's, not the row's.** Most rows of this suite open contexts
 *  of their own - `asUser(browser, "alice")`, `withAlice(browser, ...)` (e2e/users.ts) - and those
 *  are untouched: they take `{ browser }`, never instantiate the `context` fixture, and so never
 *  reach the override below or pay for it. What the override replaces is the other shape, the
 *  rows that take Playwright's own `page` or `context`, whose files each wrote the reset and the
 *  sign-in into one hook:
 *
 *      test.beforeEach(async ({ context }) => {
 *        await resetDatabase();
 *        await signIn(context, "alice");
 *      });
 *
 *  The order inside that hook is load-bearing, which is why the override names `freshDatabase`
 *  among its own fixtures: the sign-in carries the cookie e2e/api.ts holds for alice, and that
 *  cookie authenticates only because the reset put her `user_sessions` row back at the generation
 *  it names (the head comment of e2e/users.ts). Naming the reset fixture is what makes Playwright
 *  set it up first, so the order is kept here once instead of in each file that happened to
 *  write it.
 *
 *  **How a row opts out.** The `signedIn` option is the login the default context is signed in
 *  as, `"alice"` unless a file says otherwise, and `false` leaves that context signed out:
 *
 *      test.use({ signedIn: false });   // the reader nobody signed in
 *      test.use({ signedIn: "bob" });   // the default context is bob's
 *
 *  It is read where Playwright reads any option - at file scope, or inside a `test.describe` -
 *  and it governs the default context alone. A row that opens its own context signs that one in
 *  itself, as it always has.
 *
 *  The stubbed layer takes no part in any of this: it reaches no server, no database and no
 *  sign-in, and declares a `test` of its own (e2e/stub/stub-test.ts). So does the containerised
 *  visual review (e2e/visual.e2e.ts), whose rows seed outside Playwright.
 */

import { test as base } from "@playwright/test";

import * as api from "./api";
import {
  type BlockSeed,
  resetDatabase,
  runBlockStates,
  type SeededIds,
  stackBlockStates,
} from "./reset";
import { signIn } from "./users";

export type { BlockSeed, SeededIds } from "./reset";

/** How many times this worker's rows have called `blockState`, which `freshDatabase` reads to
 *  hold a row to its block's `seededByBlock`. */
let blockStateCalls = 0;

/** The annotation of a row that reads no state of the server, which `freshDatabase` neither resets
 *  for nor holds to a block's state, so it may sit in a `seededByBlock` block. */
export const NO_SERVER_STATE = {
  description: "the row writes its page itself",
  type: "no-server-state",
};

/** What a spec may set with `test.use`. */
type DispatchOptions = {
  /** The login Playwright's own `context` is signed in as, or `false` for a context nobody
   *  signed in. */
  signedIn: string | false;
  /** The block's rows each take their state from `blockState`, so no row of it is reset. */
  seededByBlock: boolean;
};

/** What this `test` adds beyond the options. */
type DispatchFixtures = {
  /** The emptied database a row starts from by default. It is automatic, so no row asks for it,
   *  and it carries no value: what a row takes from it is that it ran. The serial group of
   *  e2e/conversation-large.e2e.ts overrides it with no reset, since its rows read the one seed
   *  its `beforeAll` writes after a reset of its own; a block that declares `seededByBlock`
   *  resets nothing either, and this holds each of its rows to calling `blockState`. */
  freshDatabase: undefined;
};

/** What this `test` holds for each worker. */
type DispatchWorkerFixtures = {
  /** The row's block state: the ids `seed` made, from a fresh copy of the database the seed left,
   *  which the worker's first row of the block seeds (`blockStates`, e2e/reset.ts). */
  blockState: <Ids extends SeededIds>(seed: BlockSeed<Ids>) => Promise<Ids>;
};

export const test = base.extend<DispatchOptions & DispatchFixtures, DispatchWorkerFixtures>({
  signedIn: ["alice", { option: true }],
  seededByBlock: [false, { option: true }],
  blockState: [
    // biome-ignore lint/correctness/noEmptyPattern: the worker's states take no other fixture.
    async ({}, use) => {
      const states = stackBlockStates(
        api,
        (title, body) => base.step(title, body),
        (type, description) => base.info().annotations.push({ description, type })
      );
      try {
        await use((seed) => {
          blockStateCalls += 1;
          return states.state(seed);
        });
      } finally {
        await states.dispose();
      }
    },
    { scope: "worker" },
  ],
  freshDatabase: [
    async ({ seededByBlock }, use, testInfo) => {
      // The run seeds its block states beside the workers' start, in the stacks' own databases
      // and servers (e2e/run-block-states.ts). A row of a block waits for its stack in its seed
      // phase (`blockState`); every other row waits here, before it touches the stack.
      if (!seededByBlock) await runBlockStates();
      // A row that reads no state of the server - it writes its page itself - declares
      // `{ annotation: NO_SERVER_STATE }`, and takes neither a reset nor a block's state.
      if (testInfo.annotations.some(({ type }) => type === NO_SERVER_STATE.type)) {
        await use(undefined);
        return;
      }
      const before = blockStateCalls;
      if (!seededByBlock) await resetDatabase();
      await use(undefined);
      if (testInfo.status !== testInfo.expectedStatus) return;
      if (seededByBlock && blockStateCalls === before) {
        throw new Error(
          "This row's block declares test.use({ seededByBlock: true }), so nothing reset the " +
            "database before it, and the row never called blockState: it read what the row " +
            "before it left. Call blockState in the row, or drop seededByBlock from its block."
        );
      }
      if (!seededByBlock && blockStateCalls !== before) {
        throw new Error(
          "This row called blockState in a block that does not declare test.use({ " +
            "seededByBlock: true }), so it paid for the reset that the copy replaces. Declare it " +
            "in the row's describe block."
        );
      }
    },
    { auto: true },
  ],
  // `freshDatabase` is in this list for its order rather than for its value, hence the unused
  // binding: naming it is what makes Playwright empty the database before this fixture signs
  // anyone in, which is the order the hooks this replaces were written in.
  context: async ({ context, signedIn, freshDatabase: _resetFirst }, use) => {
    if (signedIn !== false) {
      await signIn(context, signedIn);
    }
    await use(context);
  },
});

/** What a spec takes from Playwright beside this `test`, re-exported so a converted file has one
 *  import line rather than two: `devices` and `expect`, and the types the suite's specs name. A
 *  type Playwright exports and no spec names yet is not here; add it when a spec needs it. */
export type {
  APIResponse,
  Browser,
  BrowserContext,
  CDPSession,
  Locator,
  Page,
  Request,
  Response,
  Route,
  TestInfo,
  WebSocket,
  WebSocketRoute,
} from "@playwright/test";
export { devices, expect } from "@playwright/test";

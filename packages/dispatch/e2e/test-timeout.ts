/** Every row's own budget, in milliseconds: a measured 60 s, sized above the 29.9 s passing tail on
 *  four-worker CI runners, so healthy rows finish and hangs still fail fast (e2e/README.md, "The
 *  Playwright configuration").
 *
 *  `e2e/playwright.config.ts` sets it as the config's `timeout`, and `e2e/visual-seed.ts` keeps its
 *  corpus on one day until the last visual row's page has drawn within it (`e2e/visual-day.ts`).
 *  It is a module of its own, as `e2e/expect-timeout.ts` is, because the seed must not import the
 *  config. */
export const testTimeout = 60_000;

/** @stack stub
 *  The layout rule read on every page: each route of `e2e/layout-routes.ts`, over the review
 *  corpus and the stress layer of `e2e/layout-seed.ts`, at every width and in every state, by
 *  `checkLayout` (`e2e/layout-check.ts`). A layout reading is what the browser draws from the
 *  page's GET answers and the frames its document and live sockets carry, with no write of the
 *  row's own read back, so each row runs against its recording rather than against a harness
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer"): the HAR answers the HTTP reads,
 *  and `e2e/layout-sockets.ts` answers the sockets from the frames the recording run kept.
 *
 *  A row fails on any breach a reading finds, on a group the route must mark and the page does
 *  not, and on a page that drew too little. Each reading prints one `LAYOUT …` line to stdout.
 *  Re-record after a change to the stress layer or to what a page reads:
 *  `bun run e2e:stub:record -- layout-rule.stub`. */
import { expectTimeout } from "./expect-timeout";
import { checkLayout, layoutRowTimeoutMs } from "./layout-check";
import { layoutCases } from "./layout-routes";
import { seedLayoutStress } from "./layout-seed";
import { answerIssueReadMarks, routeLayoutSockets } from "./layout-sockets";
import { stubbed } from "./stub/stub-test";

// The seed runs in a recording run alone, against the harness; a replay hands each row the
// scene that run wrote.
const stubTest = stubbed(() => seedLayoutStress({ boundMs: expectTimeout }));

// The pages format dates and numbers in the browser's language and time zone, so the text widths
// a reading measures would move with the host's; these pin them, as `going-operators.e2e.ts`
// pins its time zone.
stubTest.use({ locale: "en-US", timezoneId: "UTC" });
// Only the two unmodified rows reserve a classic scrollbar. Every pair uses the default context.
const testWithClassicScrollbar = stubTest.extend({
  launchOptions: { ignoreDefaultArgs: ["--hide-scrollbars"] },
});

for (const layoutCase of layoutCases) {
  const test = layoutCase.scrollbar === "classic" ? testWithClassicScrollbar : stubTest;
  // SLOW(>=2s): fresh candidate/reference loads and reader actions at the descriptor's widths.
  test(layoutCase.title, async ({ page, scene }, testInfo) => {
    test.setTimeout(layoutRowTimeoutMs(layoutCase));
    // DIAG ONLY, never pushed: the page's breadcrumbs, its long tasks and errors, with times.
    page.on("console", (message) => {
      if (message.text().startsWith("DIAG")) console.log(`PAGE ${Date.now()} ${message.text()}`);
    });
    page.on("pageerror", (error) => console.log(`PAGE ${Date.now()} PAGEERROR ${error.message}`));
    await page.context().addInitScript(() => {
      new PerformanceObserver((list) => {
        for (const entry of list.getEntries()) {
          if (entry.duration >= 300) {
            console.debug(`DIAG longtask ${Math.round(entry.startTime)} ${Math.round(entry.duration)}`);
          }
        }
      }).observe({ buffered: true, type: "longtask" });
      window.addEventListener("error", (event) => console.debug(`DIAG error ${event.message}`));
      // React's devtools hook: count commits, and in every 25th one name the components where a
      // render started (rendered while the parent did not), by their source and first element.
      interface Fiber {
        readonly alternate: Fiber | null;
        readonly child: Fiber | null;
        readonly flags: number;
        readonly sibling: Fiber | null;
        readonly stateNode: unknown;
        readonly tag: number;
        readonly type: unknown;
      }
      const realNow = performance.now.bind(performance);
      const triggers = new Map<string, number>();
      let commits = 0;
      let reportedCommits = 0;
      let lastCommitReport = realNow();
      let commitReports = 0;
      const sourceOf = (type: unknown): string => {
        const inner =
          typeof type === "object" && type !== null
            ? ((type as { render?: unknown; type?: unknown }).render ?? (type as { type?: unknown }).type)
            : type;
        return String(inner).replace(/\s+/g, " ").slice(0, 160);
      };
      const firstElement = (fiber: Fiber): string => {
        const stack: Fiber[] = fiber.child === null ? [] : [fiber.child];
        while (stack.length > 0) {
          const next = stack.shift();
          if (next === undefined) break;
          if (next.tag === 5 && next.stateNode instanceof Element) {
            const el = next.stateNode;
            const data = [...el.attributes]
              .filter(({ name }) => name.startsWith("data-") || name === "aria-label" || name === "role")
              .map(({ name, value }) => `${name}=${value.slice(0, 40)}`)
              .join(" ");
            return `<${el.tagName.toLowerCase()} ${data}>`;
          }
          if (next.child !== null) stack.push(next.child);
        }
        return "no element";
      };
      const perRoot = new WeakMap<object, number>();
      const previous = new WeakMap<object, WeakSet<Fiber>>();
      /** The fields of a TanStack Query cache event this probe reads. */
      interface QueryEvent {
        readonly action?: { readonly type?: string };
        readonly query?: { readonly queryKey?: unknown };
        readonly type: string;
      }
      const clients = new WeakSet<object>();
      const cacheEvents = new Map<string, number>();
      let lastEventReport = realNow();
      let eventReports = 0;
      (window as unknown as { __REACT_DEVTOOLS_GLOBAL_HOOK__: unknown }).__REACT_DEVTOOLS_GLOBAL_HOOK__ = {
        checkDCE: () => undefined,
        inject: () => 1,
        isDisabled: false,
        onCommitFiberRoot: (_id: number, root: { current: Fiber }) => {
          commits += 1;
          // The first commits name the query client a provider holds: count its cache's events.
          if (commits < 400) {
            const stack: Fiber[] = [root.current];
            let visited = 0;
            while (stack.length > 0 && visited < 400) {
              const fiber = stack.pop();
              if (fiber === undefined) break;
              visited += 1;
              const props = (fiber as unknown as { memoizedProps?: { client?: unknown } }).memoizedProps;
              const client = props?.client as
                | { getQueryCache?: () => { subscribe: (listener: (event: QueryEvent) => void) => void } }
                | undefined;
              if (client?.getQueryCache !== undefined && !clients.has(client)) {
                clients.add(client);
                client.getQueryCache().subscribe((event) => {
                  const key = `${event.type}${event.action?.type === undefined ? "" : `/${event.action.type}`} ${JSON.stringify(event.query?.queryKey).slice(0, 120)}`;
                  cacheEvents.set(key, (cacheEvents.get(key) ?? 0) + 1);
                });
              }
              if (fiber.child !== null) stack.push(fiber.child);
              if (fiber.sibling !== null) stack.push(fiber.sibling);
            }
          }
          const sinceEvents = realNow() - lastEventReport;
          if (sinceEvents > 3000 && eventReports < 14 && cacheEvents.size > 0) {
            const total = [...cacheEvents.values()].reduce((a, b) => a + b, 0);
            const top = [...cacheEvents.entries()].sort((a, b) => b[1] - a[1]).slice(0, 12);
            console.debug(
              `DIAG cache events ${total} in ${Math.round(sinceEvents)} ms (${clients.size} clients):\n  ${top.map(([key, n]) => `${n} ${key}`).join("\n  ")}`
            );
            cacheEvents.clear();
            lastEventReport = realNow();
            eventReports += 1;
          }
          // A fiber React rendered in this commit is a new object; an untouched subtree keeps the
          // objects of the root's last commit. So each 25th commit of a root records its fibers,
          // and the root's next commit counts the components that are new objects.
          const rootCommits = (perRoot.get(root) ?? 0) + 1;
          perRoot.set(root, rootCommits);
          const walk = (visit: (fiber: Fiber, parentRendered: boolean) => boolean) => {
            const stack: [Fiber, boolean][] = [[root.current, false]];
            let visited = 0;
            while (stack.length > 0 && visited < 60000) {
              const entry = stack.pop();
              if (entry === undefined) break;
              const [fiber, parentRendered] = entry;
              visited += 1;
              const passDown = visit(fiber, parentRendered);
              if (fiber.sibling !== null) stack.push([fiber.sibling, parentRendered]);
              if (fiber.child !== null) stack.push([fiber.child, passDown]);
            }
          };
          const before = previous.get(root);
          if (before !== undefined) {
            previous.delete(root);
            walk((fiber, parentRendered) => {
              const component = [0, 1, 11, 15].includes(fiber.tag);
              if (!component) return parentRendered;
              const rendered = fiber.alternate !== null && !before.has(fiber);
              if (rendered && !parentRendered) {
                const key = `${sourceOf(fiber.type)} @ ${firstElement(fiber)}`;
                triggers.set(key, (triggers.get(key) ?? 0) + 1);
              }
              return rendered;
            });
          } else if (rootCommits % 25 === 0) {
            const seen = new WeakSet<Fiber>();
            walk((fiber, parentRendered) => {
              seen.add(fiber);
              return parentRendered;
            });
            previous.set(root, seen);
          }
          const now = realNow();
          if (now - lastCommitReport > 3000 && commitReports < 12) {
            const top = [...triggers.entries()].sort((a, b) => b[1] - a[1]).slice(0, 6);
            console.debug(
              `DIAG commits ${commits - reportedCommits} in ${Math.round(now - lastCommitReport)} ms; render roots in sampled commits:\n  ${top.map(([key, n]) => `${n} ${key}`).join("\n  ")}`
            );
            triggers.clear();
            reportedCommits = commits;
            lastCommitReport = now;
            commitReports += 1;
          }
        },
        onCommitFiberUnmount: () => undefined,
        onPostCommitFiberRoot: () => undefined,
        renderers: new Map(),
        supportsFiber: true,
      };
      // The page's timers run on Playwright's clock once the row fixes its time. A native beat
      // reports each second in which the clock's own timers did not run, with the clock's state.
      const nativeSetTimeout = window.setTimeout.bind(window);
      const nativeNow = performance.now.bind(performance);
      let lastFake = nativeNow();
      let started = false;
      let reported = 0;
      const fakeBeat = () => {
        lastFake = nativeNow();
        window.setTimeout(fakeBeat, 100);
      };
      /** The private state of Playwright 1.64.1's clock controller this beat reads. */
      interface ClockState {
        readonly _currentRealTimeTimer?: { readonly callAt: number; readonly promise?: unknown };
        readonly _duringTick: boolean;
        readonly _now: { readonly isFixedTime: boolean; readonly ticks: number };
        readonly _realTime?: unknown;
        readonly _timers: Map<number, { readonly callAt: number; readonly func: unknown; readonly type: string }>;
      }
      const beat = () => {
        const clock = (globalThis as unknown as { __pwClock?: { controller: ClockState } })
          .__pwClock?.controller;
        if (clock !== undefined && !started) {
          started = true;
          lastFake = nativeNow();
          window.setTimeout(fakeBeat, 100);
        }
        const now = nativeNow();
        if (clock !== undefined && started && now - lastFake > 1000 && now - reported > 1000) {
          reported = now;
          const timers = [...clock._timers.values()].sort((a, b) => a.callAt - b.callAt);
          const current = clock._currentRealTimeTimer;
          console.debug(
            `DIAG stall ${Math.round(now - lastFake)} ms at ${Math.round(now)}: ticks=${Math.round(clock._now.ticks)} fixed=${clock._now.isFixedTime} realTime=${clock._realTime !== undefined} loop=${current === undefined ? "none" : current.promise === undefined ? `armed@${Math.round(current.callAt)}` : "running"} duringTick=${clock._duringTick} timers=${timers.length} first=${timers
              .slice(0, 6)
              .map((t) => `${t.type}@${Math.round(t.callAt)}:${String(t.func).replace(/\s+/g, " ").slice(0, 100)}`)
              .join(" | ")}`
          );
        }
        nativeSetTimeout(beat, 250);
      };
      nativeSetTimeout(beat, 250);
    });
    const keep = await routeLayoutSockets(page, testInfo);
    await answerIssueReadMarks(page);
    try {
      await checkLayout(page, layoutCase, scene);
    } finally {
      // A recording run keeps what the sockets carried even when the row's own judgement fails,
      // as its HAR is kept: a recording is made before the judgement that reads it.
      keep();
    }
  });
}

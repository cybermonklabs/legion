import { expect, test } from "bun:test";
import { statSync } from "node:fs";
import type { CDPSession, Page, Request } from "@playwright/test";

import { failures } from "./shot";
import { eachSize, useShotFixture } from "./shot-fixture";
import { LIMITS, type Pages, SIZES, shoot } from "./shot-page";

const fixture = useShotFixture();

test("a page that settles, answered and on the contract, passes at both sizes with a PNG each", async () => {
  const taken = await fixture.shot("/ok.html");

  expect(failures(taken)).toEqual([]);
  expect(taken.sizes.map(({ size }) => size.name)).toEqual(["desktop", "phone"]);
  for (const size of taken.sizes) {
    expect(size.settledMs).toBeGreaterThan(0);
    expect(statSync(size.png ?? "").size).toBeGreaterThan(1000);
    expect(size.checks.map((check) => check.text)).toContain("the screenshot is not blank");
  }
}, 60_000);

test("a page stuck on its loading line fails at each size and still saves its PNG", async () => {
  const taken = await fixture.shot("/stuck.html", []);

  for (const size of taken.sizes) {
    const reasons = size.checks.filter((check) => !check.ok).map((check) => check.text);
    expect(reasons).toHaveLength(1);
    expect(reasons[0]).toMatch(
      /^still shows "Loading issue…" \d+\.\d s after the page's last request$/u
    );
    expect(statSync(size.png ?? "").size).toBeGreaterThan(1000);
  }
}, 60_000);

test("a page that draws nothing fails at each size as a blank screenshot", async () => {
  const failing = failures(await fixture.shot("/blank.html", []));

  expect(failing).toHaveLength(2);
  for (const [at, size] of SIZES.entries()) {
    expect(failing[at]).toMatch(
      new RegExp(
        `^${size.name}: the screenshot is blank: every pixel is rgba?\\(255, 255, 255`,
        "u"
      )
    );
  }
}, 60_000);

test("a text the page does not show fails at each size", async () => {
  const failing = failures(await fixture.shot("/ok.html", ["Projects ready", "Sign in"]));

  expect(failing).toEqual(eachSize('does not show "Sign in"'));
}, 60_000);

test("a loading line that came from the fake's data is content, not a loading screen", async () => {
  expect(failures(await fixture.shot("/data-line.html", ["Loading the next chapter…"]))).toEqual(
    []
  );
}, 60_000);

test("a loading line the app writes stays a loading screen when the fake's data holds the same words", async () => {
  const failing = failures(await fixture.shot("/stuck-with-data.html", []));

  expect(failing).toHaveLength(2);
  for (const [at, size] of SIZES.entries()) {
    expect(failing[at]).toStartWith(`${size.name}: still shows "Loading issue…"`);
  }
}, 60_000);

test("a loading line drawn from several text pieces is still a loading screen", async () => {
  const failing = failures(await fixture.shot("/split-line.html", []));

  expect(failing).toHaveLength(2);
  for (const [at, size] of SIZES.entries()) {
    expect(failing[at]).toStartWith(`${size.name}: still shows "Loading people…"`);
  }
}, 60_000);

test("a live socket that opens only after the page was given up on fails at each size", async () => {
  const late: Pages = {
    close: fixture.pages.close,
    async open(size, dark, origin) {
      const page = await fixture.pages.open(size, dark, origin);
      const screenshot = page.screenshot.bind(page);
      page.screenshot = async (options) => {
        await page.evaluate(async () => {
          const openLive: unknown = Reflect.get(window, "openLive");
          if (typeof openLive !== "function") throw new Error("the page has no openLive");
          await openLive();
        });
        return await screenshot(options);
      };
      return page;
    },
  };
  const taken = await shoot(late, fixture.target, {
    dark: false,
    expects: ["Projects ready"],
    out: fixture.out,
    route: "/late-socket.html",
    sizes: SIZES,
  });
  const failing = failures(taken);

  expect(taken.sizes.map((size) => size.settledMs)).toEqual([undefined, undefined]);
  expect(failing).toHaveLength(2);
  for (const [at, size] of SIZES.entries()) {
    expect(failing[at]).toMatch(
      new RegExp(
        `^${size.name}: did not settle: the live socket /ws/live had not opened \\d+\\.\\d s after the page's last request$`,
        "u"
      )
    );
  }
}, 60_000);

test("a page without the live socket fails at each size", async () => {
  expect(failures(await fixture.shot("/no-socket.html"))).toEqual(
    eachSize("the live socket /ws/live did not open")
  );
}, 60_000);

test("a responsive page without a live socket is diagnosed at the settle deadline", async () => {
  const { pollMs, settleMs, stuckMs } = LIMITS;
  LIMITS.settleMs = 1_200;
  LIMITS.pollMs = LIMITS.settleMs + pollMs;
  LIMITS.stuckMs = Number.POSITIVE_INFINITY;
  let settleReads = 0;
  try {
    const taken = await observedPage("/no-socket.html", ["Projects ready"], async (page) => {
      const goto = page.goto.bind(page);
      page.goto = async (...args) => {
        const response = await goto(...args);
        await page.waitForLoadState("load");
        await page.getByText("Projects ready", { exact: true }).waitFor();
        return response;
      };
      const evaluate = page.evaluate.bind(page);
      page.evaluate = (...args: Parameters<Page["evaluate"]>) => {
        const marks: unknown = args[1];
        if (
          typeof marks === "object" &&
          marks !== null &&
          "capture" in marks &&
          marks.capture === undefined
        ) {
          settleReads++;
        }
        return evaluate(...args);
      };
    });
    expect(failures(taken)).toEqual(["desktop: the live socket /ws/live did not open"]);
    expect(settleReads).toBe(1);
  } finally {
    LIMITS.pollMs = pollMs;
    LIMITS.settleMs = settleMs;
    LIMITS.stuckMs = stuckMs;
  }
}, 10_000);

test("a live socket that opens and then closes fails at each size", async () => {
  expect(failures(await fixture.shot("/closing.html"))).toEqual(
    eachSize("the live socket /ws/live opened and then closed")
  );
}, 60_000);

test("a page that ends on another origin fails at each size", async () => {
  expect(failures(await fixture.shot("/elsewhere.html", []))).toEqual(
    eachSize(
      `the page ended on ${fixture.fake.url}/__fake/report, not on ${fixture.target.pageUrl}`
    )
  );
}, 60_000);

test("a page that passes through another origin and comes back passes", async () => {
  const taken = await fixture.shot("/bounce.html");

  expect(failures(taken)).toEqual([]);
}, 60_000);

test("the live socket of a page the run left does not count for the page it ended on", async () => {
  expect(failures(await fixture.shot("/bounce-to-no-socket.html"))).toEqual(
    eachSize("the live socket /ws/live did not open")
  );
}, 60_000);

test("a warm browser keeps no stored state from one run to the next", async () => {
  await fixture.shot("/storage.html", ["Nothing stored"]);

  expect(failures(await fixture.shot("/storage.html", ["Nothing stored"]))).toEqual([]);
}, 60_000);

async function observedPage(
  route: string,
  expects: readonly string[],
  prepare: (page: Page) => Promise<void>
) {
  return await shoot(
    {
      close: fixture.pages.close,
      async open(size, dark, origin) {
        const page = await fixture.pages.open(size, dark, origin);
        await prepare(page);
        return page;
      },
    },
    fixture.target,
    { dark: false, expects, out: fixture.out, route, sizes: SIZES.slice(0, 1) }
  );
}

async function loadingWords(page: Page, title: string) {
  await page.route("**/auth/shot-test/chapter", (route) => route.fulfill({ json: { title } }));
}

test("third-round seeded text can equal the app's literal loading text", async () => {
  const taken = await observedPage("/data-line.html", ["Loading issue…"], (page) =>
    loadingWords(page, "Loading issue…")
  );
  expect(failures(taken)).toEqual([]);
}, 10_000);

test("third-round a visible loading status stays a failure when seeded data repeats it", async () => {
  const taken = await observedPage("/data-line.html", [], async (page) => {
    await loadingWords(page, "Loading machine logins…");
    await page.addInitScript(() => {
      addEventListener("DOMContentLoaded", () => {
        document.getElementById("shown")?.setAttribute("role", "status");
      });
    });
  });
  expect(failures(taken)).toEqual([
    expect.stringContaining('still shows "Loading machine logins…"'),
  ]);
}, 10_000);

test("third-round a loading screen captured between two ready states fails", async () => {
  const taken = await observedPage("/ok.html", ["Projects ready"], async (page) => {
    const screenshot = page.screenshot.bind(page);
    page.screenshot = async (options) => {
      await page.locator("#shown").evaluate((element) => {
        element.textContent = "Loading issue…";
      });
      const png = await screenshot(options);
      await page.locator("#shown").evaluate((element) => {
        element.textContent = "Projects ready";
      });
      return png;
    };
  });
  expect(failures(taken)).toEqual([expect.stringContaining("changed during capture")]);
}, 10_000);

test("a ready page with an editable control passes capture", async () => {
  const taken = await observedPage("/ok.html", ["Projects ready"], async (page) => {
    await page.addInitScript(() => {
      addEventListener("DOMContentLoaded", () => {
        const input = document.createElement("input");
        input.setAttribute("aria-label", "Search projects");
        document.body.append(input);
      });
    });
  });
  expect(failures(taken)).toEqual([]);
  expect(taken.sizes[0]?.png).toBeDefined();
}, 10_000);

test("a settled page can update unrelated text during capture", async () => {
  const taken = await observedPage("/ok.html", ["Projects ready"], async (page) => {
    const screenshot = page.screenshot.bind(page);
    page.screenshot = async (options) => {
      await page.evaluate(() => {
        const elapsed = document.createElement("p");
        elapsed.textContent = "Elapsed: one second";
        document.body.append(elapsed);
      });
      return await screenshot(options);
    };
  });
  expect(failures(taken)).toEqual([]);
}, 10_000);

test("a settled page can finish a background API request during capture", async () => {
  const taken = await observedPage("/ok.html", ["Projects ready"], async (page) => {
    const screenshot = page.screenshot.bind(page);
    page.screenshot = async (options) => {
      await page.evaluate(async () => {
        const response = await fetch("/api/v1/projects", { cache: "no-store" });
        if (!response.ok) throw new Error(`projects returned ${response.status}`);
        await response.json();
      });
      return await screenshot(options);
    };
  });
  expect(failures(taken)).toEqual([]);
}, 10_000);

for (const [stream, description, failure] of [
  ["pending", "a background response still streaming during capture can pass", undefined],
  ["aborted", "a background response canceled after its headers can pass", undefined],
  [
    "error",
    "a server error during capture fails even if its body never finishes",
    "GET /api/v1/projects?shot-stream=error 503",
  ],
  [
    "broken",
    "a broken response body fails even after the page has settled",
    "the body could not be read for GET /api/v1/projects?shot-stream=broken 200",
  ],
] as const) {
  test(description, async () => {
    const taken = await observedPage("/ok.html", ["Projects ready"], async (page) => {
      const screenshot = page.screenshot.bind(page);
      page.screenshot = async (options) => {
        await page.evaluate(async (kind) => {
          const controller = new AbortController();
          const response = await fetch(`/api/v1/projects?shot-stream=${kind}`, {
            signal: controller.signal,
          });
          if (response.status !== (kind === "error" ? 503 : 200)) {
            throw new Error(`projects returned ${response.status}`);
          }
          const reader = response.body?.getReader();
          if (reader === undefined || (await reader.read()).done) {
            throw new Error("projects did not start streaming its response body");
          }
          if (kind === "aborted") {
            controller.abort();
            const rejected = await reader.read().then(
              () => false,
              (error: unknown) => error instanceof DOMException && error.name === "AbortError"
            );
            if (!rejected) throw new Error("the browser did not abort the response body");
          } else if (kind === "broken") {
            const result = reader.read().then(
              () => false,
              (error: unknown) => error instanceof TypeError
            );
            const disconnect = await fetch("/shot-test/disconnect");
            if (!disconnect.ok || !(await result)) {
              throw new Error("the browser did not see the transport failure");
            }
          }
        }, stream);
        return await screenshot(options);
      };
    });
    expect(failures(taken)).toEqual(
      failure === undefined ? [] : [expect.stringContaining(failure)]
    );
  }, 10_000);
}

test("an expected text that disappears during capture and returns afterward still fails", async () => {
  const taken = await observedPage("/ok.html", ["Projects ready"], async (page) => {
    const screenshot = page.screenshot.bind(page);
    page.screenshot = async (options) => {
      const shown = page.locator("#shown");
      await shown.evaluate((element) => {
        element.textContent = "No projects shown";
      });
      const png = await screenshot(options);
      await shown.evaluate((element) => {
        element.textContent = "Projects ready";
      });
      return png;
    };
  });
  expect(failures(taken)).toEqual([expect.stringContaining("changed during capture")]);
}, 10_000);

test("third-round an embedded frame's live socket does not count", async () => {
  const taken = await observedPage("/no-socket.html", ["Projects ready"], async (page) => {
    await page.addInitScript(() => {
      if (window !== window.top) return;
      addEventListener("DOMContentLoaded", () => {
        const frame = document.createElement("iframe");
        frame.src = "/ok.html";
        document.body.append(frame);
      });
    });
  });
  expect(failures(taken)).toContain("desktop: the live socket /ws/live did not open");
}, 10_000);

test("a request without an end of a document the page left does not keep the page busy", async () => {
  const settleMs = LIMITS.settleMs;
  LIMITS.settleMs = 5_000;
  const left: string[] = [];
  try {
    const taken = await observedPage("/bounce.html", ["Projects ready"], async (page) => {
      const on = page.on.bind(page) as (event: string, listener: (value: Request) => void) => Page;
      Reflect.set(page, "on", (event: string, listener: (value: Request) => void) =>
        on(event, (value) => {
          const ends = event === "requestfinished" || event === "requestfailed";
          const away =
            event.startsWith("request") && new URL(value.url()).origin !== fixture.target.pageUrl;
          if (away && ends) return;
          if (away) left.push(value.url());
          listener(value);
        })
      );
    });
    expect(failures(taken)).toEqual([]);
    expect(left).toHaveLength(1);
  } finally {
    LIMITS.settleMs = settleMs;
  }
}, 10_000);

test("an open request of the document the page came back to keeps the page busy, also when its commit is heard late", async () => {
  const stuckMs = LIMITS.stuckMs;
  LIMITS.stuckMs = 700;
  const order: string[] = [];
  const childSeen = Promise.withResolvers<void>();
  const returnUrl = `${fixture.target.pageUrl}/ok.html`;
  let restore = () => {};
  try {
    const taken = await observedPage("/bounce.html", ["Projects ready"], async (page) => {
      page.on("request", (request) => {
        if (
          request.isNavigationRequest() &&
          request.url() === returnUrl &&
          request.frame() !== page.mainFrame()
        ) {
          order.push("child");
          childSeen.resolve();
        }
      });
      const context = page.context();
      const { newCDPSession } = context;
      const open = newCDPSession.bind(context);
      restore = () => {
        context.newCDPSession = newCDPSession;
      };
      context.newCDPSession = async (target) => {
        const session = await open(target);
        const on = session.on.bind(session) as (
          event: string,
          listener: (value: unknown) => void
        ) => CDPSession;
        Reflect.set(session, "on", (event: string, listener: (value: unknown) => void) =>
          on(event, (value) => {
            if (event !== "Page.frameNavigated") return listener(value);
            const { frame } = value as { frame: { parentId?: string; url: string } };
            if (frame.parentId !== undefined || frame.url !== returnUrl) return listener(value);
            void childSeen.promise.then(() => {
              order.push("commit");
              listener(value);
            });
          })
        );
        return session;
      };
      await page.route("**/api/v1/projects", async (route) => {
        if (route.request().frame() !== page.mainFrame()) return route.fulfill({ json: {} });
        order.push("projects");
        await page.evaluate(() => {
          const frame = document.createElement("iframe");
          frame.src = location.href;
          document.body.append(frame);
        });
        await childSeen.promise;
        await Bun.sleep(1_500);
        order.push("release");
        await route.continue();
      });
    });
    expect(order.slice(0, 3)).toEqual(["projects", "child", "commit"]);
    expect(failures(taken)).toEqual([]);
    expect(order[3]).toBe("release");
  } finally {
    restore();
    LIMITS.stuckMs = stuckMs;
  }
}, 10_000);

test("third-round an unresponsive renderer stops at the settle deadline", async () => {
  const settleMs = LIMITS.settleMs;
  LIMITS.settleMs = 1_200;
  let hanging: Page | undefined;
  try {
    const taken = await Promise.race([
      observedPage("/ok.html", [], async (page) => {
        hanging = page;
        const evaluate = page.evaluate.bind(page);
        page.evaluate = (...args: Parameters<Page["evaluate"]>) => {
          void evaluate(() => {
            const frames: number[] = [];
            while (frames.length >= 0) frames.push(frames.pop() ?? 0);
          }).catch(() => undefined);
          return evaluate(...args);
        };
      }),
      Bun.sleep(3_000).then(() => {
        throw new Error("the capture is still waiting on the hung renderer after 3 s");
      }),
    ]);
    expect(failures(taken)).toContainEqual(expect.stringContaining("settle within"));
  } finally {
    LIMITS.settleMs = settleMs;
    await hanging?.close();
  }
}, 10_000);

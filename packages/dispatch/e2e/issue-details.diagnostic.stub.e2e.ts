/** @stack stub
 *  Exercises the click diagnosis of the helper that opens the issue page's folded sidebar
 *  (`openIssueDetails`, `e2e/issue-details.ts`) and of the click helpers under it, in a browser.
 *  Each row writes its own control with `page.setContent`, so it needs no recording, server
 *  response or seed: a fold's disclosure named "Details" and the box it opens, which holds the
 *  sidebar, as the page lays them out from 761 to 1279 px (`SidebarFold`). It tests normal
 *  opening, an unresponsive renderer, and delayed or completed clicks that leave the fold shut.
 *  Every row runs the helpers on `fast`, about a tenth of the suite's bounds, and each renderer
 *  hold and delay a row writes is reckoned from `fast`, so a row meets the failure a bound ends in
 *  a second or two rather than waiting out the suite's own bound. */
import { setTimeout as sleep } from "node:timers/promises";

import { errors, expect, type Page, type TestInfo } from "@playwright/test";

import { openIssueDetails } from "./issue-details";
import {
  type ClickBounds,
  clickBounds,
  clickExpandedControl,
  clickWithRendererDiagnosis,
} from "./settled";
import { stubbed } from "./stub/stub-test";

// No row takes a `scene`, so no seed ever runs and no recording is read or written.
const test = stubbed(async () => ({}));

/** The click helpers' bounds for these rows, a tenth to a twentieth of the suite's (`clickBounds`):
 *  a tenth of its state read and probe, a fifteenth of its click bound, a twentieth of its
 *  judgment bound, and a 3.1 s deadline. They keep the suite's relations: the deadline leaves more
 *  than one probe window after two click bounds and a state read (2.6 s), so a probe still starts
 *  after a retry, and it ends before two click bounds and a whole probe would (3.5 s), so that
 *  probe is cut to the deadline, as the suite's 40 s cuts its 15 s probe after two 15 s clicks. The
 *  deadline stands near the top of that span, since a loaded leg only reports the clicks later,
 *  which shortens what is left after them. The probe window is half the suite's 1 s: it is the
 *  least time a probe measures silence in, and it outlasts the 250 ms Playwright takes to report a
 *  click the deadline cuts, so no probe starts after such a click. */
const fast: ClickBounds = {
  clickActionTimeoutMs: 1_000,
  judgmentTimeoutMs: 750,
  landingTimeoutMs: 100,
  postTrialTimeoutMs: 3_100,
  preflightWindowMs: 500,
  rendererProbeTimeoutMs: 1_500,
};

/** A click handler's hold that ends inside `fast`'s click bound. */
const recoveringHoldMs = fast.clickActionTimeoutMs / 2;

/** A click handler's hold that outlasts `fast`'s click bound and the probe after it, by half a
 *  second. */
const wedgingHoldMs = fast.clickActionTimeoutMs + fast.rendererProbeTimeoutMs + 500;

/** Renderer work queued ahead of a probe: it leaves the probe one probe window of its bound to
 *  answer in. */
const busyProbeMs = fast.rendererProbeTimeoutMs - fast.preflightWindowMs;

/** How long past its bound a timed row lets a helper take to report: a leg whose workers are all
 *  busy can delay the timers and the driver by hundreds of milliseconds. */
const reportSlackMs = 1_500;

/** A row that times a failure times it on `fast`, so this reads the suite's own bounds against
 *  the project's action timeout: a wait before the click ends inside the post-trial deadline, and
 *  that deadline leaves 5 s of the action timeout to report the failure (`e2e/README.md`). */
function expectSuiteBoundsUnderActionTimeout(testInfo: TestInfo): void {
  const { postTrialTimeoutMs, preflightWindowMs, rendererProbeTimeoutMs } = clickBounds;
  expect(preflightWindowMs + rendererProbeTimeoutMs).toBeLessThan(postTrialTimeoutMs);
  expect(postTrialTimeoutMs + 5_000).toBeLessThanOrEqual(testInfo.project.use.actionTimeout ?? 0);
}

/** Draws a fold's disclosure, named "Details", and the box it opens, which holds the sidebar, as
 *  the issue page lays them out under its header from 761 to 1279 px (`SidebarFold`), with a
 *  click handler that holds the renderer for `blockForMs` and then opens the box unless `opens` is
 *  false. */
async function drawDetails(
  page: Page,
  drawing: { blockForMs?: number; opens?: boolean } = {}
): Promise<void> {
  await page.setContent(`
    <section data-testid="issue-header">
      <div data-sidebar-fold>
        <button aria-controls="sidebar-fold" aria-expanded="false" data-clicks="0" type="button">Details</button>
      </div>
      <section data-testid="issue-details" hidden id="sidebar-fold">
        <div data-issue-sidebar>Issue properties</div>
      </section>
    </section>
  `);
  await page
    .getByRole("button", { exact: true, name: "Details" })
    .evaluate((button, { blockForMs = 0, opens = true }) => {
      const panel = document.querySelector<HTMLElement>('[data-testid="issue-details"]');
      if (panel === null) throw new Error("the sidebar's fold is missing");
      button.addEventListener("click", () => {
        button.setAttribute("data-clicks", String(Number(button.getAttribute("data-clicks")) + 1));
        const until = performance.now() + blockForMs;
        while (performance.now() < until) {
          // Deliberately block the renderer after Playwright dispatches the click.
        }
        if (!opens) return;
        button.setAttribute("aria-expanded", "true");
        panel.hidden = false;
      });
    }, drawing);
}

test("Details still opens when its click returns @pr", async ({ page }) => {
  // A busy click handler recovers inside `fast`'s click bound.
  await drawDetails(page, { blockForMs: recoveringHoldMs });

  await expect(await openIssueDetails(page, fast)).toBeVisible();
});

// SLOW(>=2s): Its click holds the renderer past `fast`'s click bound and the probe after it.
test("Details reports the renderer stopped answering when its click wedges the page @pr", async ({
  page,
}) => {
  await drawDetails(page, { blockForMs: wedgingHoldMs });

  await expect(openIssueDetails(page, fast)).rejects.toThrow("the renderer stopped answering");
});

// SLOW(>=2s): The click runs past `fast`'s completion bound, then its unchanged state is read for its judgment bound.
test("Details reports a responsive renderer when its click does not land @pr", async ({ page }) => {
  await drawDetails(page, { opens: false });
  const button = page.getByRole("button", { exact: true, name: "Details" });
  const click = button.click.bind(button);
  button.click = async (options) => {
    await click(options);
    if (!options?.trial) await new Promise(() => {});
  };

  await expect(clickExpandedControl("Details", button, "open", button, fast)).rejects.toThrow(
    "the renderer answers, but the click still did not land"
  );
});

// The completed click leaves Details shut, so its state is read for `fast`'s judgment bound.
test("Details reports a completed click that leaves Details shut @pr", async ({ page }) => {
  await drawDetails(page, { opens: false });

  await expect(openIssueDetails(page, fast)).rejects.toThrow("the renderer answered the click");
});

// SLOW(>=2s): A control disabled for two of `fast`'s click bounds and a second outlasts both attempts if the trial wait is removed.
test("Details keeps the normal actionability wait before bounding its click @pr", async ({
  page,
}) => {
  await drawDetails(page);
  const button = page.getByRole("button", { exact: true, name: "Details" });
  await button.evaluate(
    (element, delay) => {
      element.setAttribute("disabled", "");
      setTimeout(() => element.removeAttribute("disabled"), delay);
    },
    fast.clickActionTimeoutMs * 2 + 1_000
  );

  await clickWithRendererDiagnosis("Details", button, fast);
  await expect(page.getByTestId("issue-details")).toBeVisible();
  await expect(button).toHaveAttribute("data-clicks", "1");
});

// SLOW(>=2s): The renderer stops after Playwright has completed the actual click, past `fast`'s state read and probe.
test("Details probes a renderer that stops while verifying a completed click @pr", async ({
  page,
}) => {
  await drawDetails(page, { opens: false });
  const button = page.getByRole("button", { exact: true, name: "Details" });
  const click = button.click.bind(button);
  button.click = async (options) => {
    await click(options);
    if (options?.trial) return;
    // Start the hold without awaiting it: the click above has already completed.
    void page
      .evaluate(
        (holdMs) => {
          const until = performance.now() + holdMs;
          while (performance.now() < until) {
            // Deliberately block the subsequent state read and probe, and half a second more.
          }
        },
        fast.landingTimeoutMs + fast.rendererProbeTimeoutMs + 500
      )
      .catch(() => undefined);
  };

  await expect(clickExpandedControl("Details", button, "open", button, fast)).rejects.toThrow(
    "the renderer stopped answering"
  );
  await expect(button).toHaveAttribute("data-clicks", "1");
});

// The dispatched click leaves Details shut, so its state is read for `fast`'s judgment bound.
test("Details never retries a dispatched click with earlier visibility failures @pr", async ({
  page,
}) => {
  await drawDetails(page, { opens: false });
  const button = page.getByRole("button", { exact: true, name: "Details" });
  const click = button.click.bind(button);
  button.click = async (options) => {
    await click(options);
    if (options?.trial) return;
    // A single Playwright action can wait for visibility, dispatch, then time out.
    throw new errors.TimeoutError(
      "locator.click: Timeout 1000ms exceeded.\nCall log:\n" +
        "  - attempting click action\n" +
        "  - element is not visible\n" +
        "  - retrying click action\n" +
        "  - performing click action"
    );
  };

  await expect(clickExpandedControl("Details", button, "open", button, fast)).rejects.toThrow(
    "the renderer answers, but the click still did not land"
  );
  await expect(button).toHaveAttribute("data-clicks", "1");
});

for (const scenario of [
  { name: "recovers", failures: 1, dispatched: "1" },
  { name: "still fails", failures: 2, dispatched: "0" },
] as const) {
  // When both attempts fail, each timeout must exhaust its state check before retrying.
  test(`Details retries only once when a pre-dispatch visibility failure ${scenario.name} @pr`, async ({
    page,
  }) => {
    await drawDetails(page);
    const button = page.getByRole("button", { exact: true, name: "Details" });
    const click = button.click.bind(button);
    let attempts = 0;
    button.click = async (options) => {
      if (options?.trial) return click(options);
      attempts += 1;
      if (attempts <= scenario.failures) {
        throw new errors.TimeoutError(
          "locator.click: Timeout 1000ms exceeded.\nCall log:\n" +
            "  - attempting click action\n" +
            "  - element is not visible"
        );
      }
      await click(options);
    };

    const opening = clickExpandedControl("Details", button, "open", button, fast);
    if (scenario.failures === 1) {
      await opening;
    } else {
      await expect(opening).rejects.toThrow("after one retry");
    }
    expect(attempts).toBe(2);
    await expect(button).toHaveAttribute("data-clicks", scenario.dispatched);
  });
}

// SLOW(>=2s): The click promise stays pending for `fast`'s completion bound, then its state is read.
test("Details bounds a click promise that ignores Playwright's deadline @pr", async ({ page }) => {
  await drawDetails(page);
  const button = page.getByRole("button", { exact: true, name: "Details" });
  const click = button.click.bind(button);
  const pending = Promise.withResolvers<void>().promise;
  button.click = async (options) => {
    await click(options);
    if (!options?.trial) await pending;
  };

  await clickExpandedControl("Details", button, "open", button, fast);
  await expect(button).toHaveAttribute("data-clicks", "1");
  await expect(page.getByTestId("issue-details")).toBeVisible();
});

// SLOW(>=2s): The real click stays pending past `fast`'s completion bound before its JavaScript probe fails.
test("Details reports a failed JavaScript probe without claiming the renderer answers @pr", async ({
  page,
}) => {
  await drawDetails(page, { opens: false });
  const button = page.getByRole("button", { exact: true, name: "Details" });
  const click = button.click.bind(button);
  button.click = async (options) => {
    await click(options);
    if (!options?.trial) await new Promise(() => {});
  };
  const evaluate = page.evaluate;
  page.evaluate = async () => {
    throw new Error("Execution context was destroyed");
  };
  try {
    await expect(clickExpandedControl("Details", button, "open", button, fast)).rejects.toThrow(
      "the click did not finish and its page JavaScript probe failed: Execution context was destroyed"
    );
  } finally {
    page.evaluate = evaluate;
  }
  await expect(page.getByRole("button", { exact: true, name: "Details" })).toHaveAttribute(
    "data-clicks",
    "1"
  );
});

// SLOW(>=2s): A handler that recovers inside `fast`'s click bound must pass; a renderer held past that bound and the probe after it must fail.
test("the generic click helper reports a renderer that stops answering @pr", async ({ page }) => {
  await drawDetails(page, { blockForMs: recoveringHoldMs });
  const recovering = page.getByRole("button", { exact: true, name: "Details" });
  await clickWithRendererDiagnosis("Details", recovering, fast);
  await expect(recovering).toHaveAttribute("data-clicks", "1");
  await expect(page.getByTestId("issue-details")).toBeVisible();

  await drawDetails(page, { blockForMs: wedgingHoldMs });
  const button = page.getByRole("button", { exact: true, name: "Details" });

  await expect(clickWithRendererDiagnosis("Details", button, fast)).rejects.toThrow(
    "the renderer stopped answering"
  );
});

test("Details opens when its state arrives seconds after a completed click @pr", async ({
  page,
}) => {
  await drawDetails(page, { opens: false });
  const button = page.getByRole("button", { exact: true, name: "Details" });
  // The panel opens three of `fast`'s state reads after a click that returned, inside its
  // judgment bound, while the renderer answers.
  await button.evaluate((element, delay) => {
    element.addEventListener("click", () => {
      setTimeout(() => {
        element.setAttribute("aria-expanded", "true");
        const panel = document.querySelector<HTMLElement>('[data-testid="issue-details"]');
        if (panel !== null) panel.hidden = false;
      }, delay);
    });
  }, fast.landingTimeoutMs * 3);

  await expect(await openIssueDetails(page, fast)).toBeVisible();
  await expect(button).toHaveAttribute("data-clicks", "1");
});

// SLOW(>=2s): The renderer stops answering before the click and stays stopped past `fast`'s probe window and probe.
test("Details reports a renderer that stopped answering before its click, before the action timeout @pr", async ({
  page,
}, testInfo) => {
  await drawDetails(page);
  const button = page.getByRole("button", { exact: true, name: "Details" });
  // A helper that waited for the renderer to answer again would report only once the hold ends.
  const holdMs = fast.preflightWindowMs + fast.rendererProbeTimeoutMs + reportSlackMs + 500;
  await page.evaluate((ms) => {
    setTimeout(() => {
      const until = performance.now() + ms;
      while (performance.now() < until) {
        // Deliberately hold the renderer before the helper's first read of the control.
      }
    }, 0);
  }, holdMs);

  const started = Date.now();
  await expect(clickExpandedControl("Details", button, "open", button, fast)).rejects.toThrow(
    "the renderer stopped answering"
  );
  expect(Date.now() - started).toBeLessThan(
    fast.preflightWindowMs + fast.rendererProbeTimeoutMs + reportSlackMs
  );
  expectSuiteBoundsUnderActionTimeout(testInfo);
});

test("the generic click helper retries once when a pre-dispatch delay ends its click @pr", async ({
  page,
}) => {
  await drawDetails(page);
  const button = page.getByRole("button", { exact: true, name: "Details" });
  const click = button.click.bind(button);
  let attempts = 0;
  button.click = async (options) => {
    if (options?.trial) return click(options);
    attempts += 1;
    if (attempts === 1) {
      throw new errors.TimeoutError(
        "locator.click: Timeout 1000ms exceeded.\nCall log:\n" +
          "  - attempting click action\n" +
          "  - element is not visible"
      );
    }
    await click(options);
  };

  await clickWithRendererDiagnosis("Details", button, fast);
  expect(attempts).toBe(2);
  await expect(button).toHaveAttribute("data-clicks", "1");
  await expect(page.getByTestId("issue-details")).toBeVisible();
});

// A second click could open what the first one's late input closes.
test("the generic click helper never retries a dispatched click @pr", async ({ page }) => {
  await drawDetails(page);
  const button = page.getByRole("button", { exact: true, name: "Details" });
  const click = button.click.bind(button);
  let attempts = 0;
  button.click = async (options) => {
    if (options?.trial) return click(options);
    attempts += 1;
    await click(options);
    // A single Playwright action can wait for visibility, dispatch, then time out.
    throw new errors.TimeoutError(
      "locator.click: Timeout 1000ms exceeded.\nCall log:\n" +
        "  - attempting click action\n" +
        "  - element is not visible\n" +
        "  - retrying click action\n" +
        "  - performing click action"
    );
  };

  await expect(clickWithRendererDiagnosis("Details", button, fast)).rejects.toThrow(
    "the renderer answers, but the click did not finish"
  );
  expect(attempts).toBe(1);
  await expect(button).toHaveAttribute("data-clicks", "1");
});

// SLOW(>=2s): The renderer stops answering before the opener reads Details' state and stays stopped past `fast`'s probe window and probe.
test("Details reports a renderer that stopped answering before its state is read, before the action timeout @pr", async ({
  page,
}, testInfo) => {
  await drawDetails(page);
  // A helper that waited for the renderer to answer again would report only once the hold ends.
  const holdMs = fast.preflightWindowMs + fast.rendererProbeTimeoutMs + reportSlackMs + 500;
  await page.evaluate((ms) => {
    setTimeout(() => {
      const until = performance.now() + ms;
      while (performance.now() < until) {
        // Deliberately hold the renderer before the opener's first read of Details.
      }
    }, 0);
  }, holdMs);

  const started = Date.now();
  await expect(openIssueDetails(page, fast)).rejects.toThrow(
    "the renderer stopped answering before its click"
  );
  expect(Date.now() - started).toBeLessThan(
    fast.preflightWindowMs + fast.rendererProbeTimeoutMs + reportSlackMs
  );
  expectSuiteBoundsUnderActionTimeout(testInfo);
});

// A held control, as `components/held-press.ts` holds one while its write is out: actionable at
// its trial click, then disabled while the page answers, so the real click never finishes. These
// two rows and the one of slow probes below run on the full lane alone (the merge queue and
// nightly): each reads the post-trial deadline of the harness's own click helpers on a page the
// row writes, which the two rows of a retry that wedges the renderer read on the pull-request
// lane too, and none reads the product (INFRA-6758 t-header-sidebar's lane budget,
// `e2e/__tests__/pull-request-lane.test.ts`).
for (const helper of ["clickWithRendererDiagnosis", "clickExpandedControl"] as const) {
  // SLOW(>=2s): The real click runs to `fast`'s click bound twice before the helper names why it did not finish.
  test(`${helper} names a click that never finishes after its trial, before the action timeout`, async ({
    page,
  }, testInfo) => {
    await drawDetails(page);
    const button = page.getByRole("button", { exact: true, name: "Details" });
    const click = button.click.bind(button);
    button.click = async (options) => {
      await click(options);
      if (options?.trial) await button.evaluate((element) => element.setAttribute("disabled", ""));
    };

    const started = Date.now();
    await expect(
      helper === "clickWithRendererDiagnosis"
        ? clickWithRendererDiagnosis("Details", button, fast)
        : clickExpandedControl("Details", button, "open", button, fast)
    ).rejects.toThrow("the renderer answers, but the click");
    expect(Date.now() - started).toBeLessThan(fast.postTrialTimeoutMs + reportSlackMs);
    expectSuiteBoundsUnderActionTimeout(testInfo);
    await expect(button).toHaveAttribute("data-clicks", "0");
  });
}

for (const helper of ["clickWithRendererDiagnosis", "clickExpandedControl"] as const) {
  // SLOW(>=2s): A real pre-dispatch timeout at `fast`'s click bound precedes a retry whose handler holds the renderer past its post-trial deadline.
  test(`${helper} keeps its post-trial deadline when a held control's retry wedges the renderer @pr`, async ({
    page,
  }, testInfo) => {
    // The retry's click lands as the retry starts, about one click bound after the trial, so a
    // hold of the rest of the deadline and half a second outlasts it by half a second at least.
    await drawDetails(page, {
      blockForMs: fast.postTrialTimeoutMs - fast.clickActionTimeoutMs + 500,
    });
    const button = page.getByRole("button", { exact: true, name: "Details" });
    const click = button.click.bind(button);
    let trialPassedAt: number | undefined;
    let attempts = 0;
    button.click = async (options) => {
      if (!options?.trial) attempts += 1;
      // Enabled here as the retry starts, not on a page timer, so the retry's first actionability
      // check finds it enabled rather than wherever Playwright's re-checks of a disabled control fall.
      if (attempts === 2) await button.evaluate((element) => element.removeAttribute("disabled"));
      await click(options);
      if (!options?.trial) return;
      trialPassedAt = Date.now();
      // Disabled through the first real click, so only its retry lands.
      await button.evaluate((element) => element.setAttribute("disabled", ""));
    };

    const reported =
      helper === "clickWithRendererDiagnosis"
        ? clickWithRendererDiagnosis("Details", button, fast)
        : clickExpandedControl("Details", button, "open", button, fast);
    const message = await reported.then(
      () => "",
      (error: unknown) => (error instanceof Error ? error.message : String(error))
    );
    expect(message).toContain("the renderer stopped answering after its click did not finish");
    // The probe after the retry is cut to the deadline. One that kept its whole bound would end
    // less than a second past the deadline, too close for a timing on a loaded leg to tell apart.
    expect(Number(/did not answer within (\d+) ms$/u.exec(message)?.[1])).toBeLessThan(
      fast.rendererProbeTimeoutMs
    );
    expect(trialPassedAt).toBeDefined();
    expect(Date.now() - (trialPassedAt ?? Number.NaN)).toBeLessThan(
      fast.postTrialTimeoutMs + reportSlackMs
    );
    expectSuiteBoundsUnderActionTimeout(testInfo);
    expect(attempts).toBe(2);
  });
}

// SLOW(>=2s): A held control's click times out twice around a busy renderer probe, and the helper fails inside `fast`'s post-trial deadline.
test("a held control with slow answering probes keeps the generic helper's post-trial deadline", async ({
  page,
}, testInfo) => {
  await drawDetails(page);
  const button = page.getByRole("button", { exact: true, name: "Details" });
  const click = button.click.bind(button);
  let trialPassedAt: number | undefined;
  button.click = async (options) => {
    await click(options);
    if (!options?.trial) return;
    trialPassedAt = Date.now();
    await button.evaluate((element) => element.setAttribute("disabled", ""));
  };

  const originalEvaluate = page.evaluate;
  const evaluate = page.evaluate.bind(page);
  const probeDurations: number[] = [];
  page.evaluate = (async (...args: Parameters<Page["evaluate"]>) => {
    if (trialPassedAt === undefined) return evaluate(...args);
    const started = Date.now();
    // Queue real renderer work ahead of the actual probe, rather than delaying or inventing its answer.
    void evaluate((busyMs) => {
      const until = performance.now() + busyMs;
      while (performance.now() < until) {
        // The renderer is busy, but answers the queued probe inside its silence bound.
      }
    }, busyProbeMs).catch(() => undefined);
    const answer = await evaluate(...args);
    probeDurations.push(Date.now() - started);
    return answer;
  }) as Page["evaluate"];
  try {
    await expect(clickWithRendererDiagnosis("Details", button, fast)).rejects.toThrow(
      /the renderer answers, but the click did not finish.*after one retry/
    );
    expect(trialPassedAt).toBeDefined();
    expect(Date.now() - (trialPassedAt ?? Number.NaN)).toBeLessThan(
      fast.postTrialTimeoutMs + reportSlackMs
    );
    expectSuiteBoundsUnderActionTimeout(testInfo);
    // One probe, between the two clicks: the retry leaves less than a probe window before the
    // deadline, so a helper that let the probe after it run would probe twice.
    expect(probeDurations).toHaveLength(1);
    for (const duration of probeDurations) {
      expect(duration).toBeGreaterThan(busyProbeMs * 0.9);
      expect(duration).toBeLessThan(fast.rendererProbeTimeoutMs);
    }
  } finally {
    page.evaluate = originalEvaluate;
  }
  await expect(button).toHaveAttribute("data-clicks", "0");
});

// SLOW(>=2s): The retry enables its held control and clicks it under 1 s before `fast`'s post-trial deadline.
test("clickExpandedControl passes a held control that its retry opens in the last second before the post-trial deadline @pr", async ({
  page,
}) => {
  await drawDetails(page);
  const button = page.getByRole("button", { exact: true, name: "Details" });
  const click = button.click.bind(button);
  let trialPassedAt: number | undefined;
  let realClicks = 0;
  button.click = async (options) => {
    if (options?.trial) {
      await click(options);
      trialPassedAt = Date.now();
      await button.evaluate((element) => element.setAttribute("disabled", ""));
      return;
    }
    realClicks += 1;
    if (realClicks === 2) {
      if (trialPassedAt === undefined) throw new Error("the retry came before the trial");
      // Enabled here, not on a page timer, the control passes the retry's first actionability
      // check, so its click lands about 900 ms before the deadline rather than where
      // Playwright's 500 ms re-check of a disabled control falls.
      await sleep(trialPassedAt + fast.postTrialTimeoutMs - 900 - Date.now());
      await button.evaluate((element) => element.removeAttribute("disabled"));
    }
    await click(options);
  };

  const originalEvaluate = page.evaluate;
  const evaluate = page.evaluate.bind(page);
  let queued = false;
  page.evaluate = (async (...args: Parameters<Page["evaluate"]>) => {
    if (trialPassedAt !== undefined && !queued) {
      queued = true;
      // Real renderer work ahead of the first probe after the trial starts the retry late enough
      // that the deadline, not `fast`'s click bound, ends its budget, so the retry can wait for the
      // last second inside it.
      void evaluate((busyMs) => {
        const until = performance.now() + busyMs;
        while (performance.now() < until) {
          // The renderer is busy, but answers the queued probe inside its silence bound.
        }
      }, busyProbeMs).catch(() => undefined);
    }
    return evaluate(...args);
  }) as Page["evaluate"];
  try {
    await clickExpandedControl("Details", button, "open", button, fast);
  } finally {
    page.evaluate = originalEvaluate;
  }
  await expect(button).toHaveAttribute("aria-expanded", "true");
  await expect(button).toHaveAttribute("data-clicks", "1");
});

/** @stack stub
 *  Exercises the Details helper's click diagnosis in a browser. Each row writes its own control
 *  with `page.setContent`, so it needs no recording, server response or seed; it tests normal
 *  opening, an unresponsive renderer, and delayed or completed clicks that leave Details shut.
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

const test = stubbed(async () => ({}));

const fast: ClickBounds = {
  clickActionTimeoutMs: 1_000,
  judgmentTimeoutMs: 750,
  landingTimeoutMs: 100,
  postTrialTimeoutMs: 3_100,
  preflightWindowMs: 500,
  rendererProbeTimeoutMs: 1_500,
};

const recoveringHoldMs = fast.clickActionTimeoutMs / 2;

const wedgingHoldMs = fast.clickActionTimeoutMs + fast.rendererProbeTimeoutMs + 500;

const busyProbeMs = fast.rendererProbeTimeoutMs - fast.preflightWindowMs;

const reportSlackMs = 1_500;

function expectSuiteBoundsUnderActionTimeout(testInfo: TestInfo): void {
  const { postTrialTimeoutMs, preflightWindowMs, rendererProbeTimeoutMs } = clickBounds;
  expect(preflightWindowMs + rendererProbeTimeoutMs).toBeLessThan(postTrialTimeoutMs);
  expect(postTrialTimeoutMs + 5_000).toBeLessThanOrEqual(testInfo.project.use.actionTimeout ?? 0);
}

async function drawDetails(
  page: Page,
  drawing: { blockForMs?: number; opens?: boolean } = {}
): Promise<void> {
  await page.setContent(`
    <section data-testid="issue-header">
      <button aria-expanded="false" data-clicks="0" type="button">Details</button>
      <section data-testid="issue-details" hidden>Issue details</section>
    </section>
  `);
  await page
    .getByRole("button", { exact: true, name: "Details" })
    .evaluate((button, { blockForMs = 0, opens = true }) => {
      const panel = document.querySelector<HTMLElement>('[data-testid="issue-details"]');
      if (panel === null) throw new Error("the Details panel is missing");
      button.addEventListener("click", () => {
        button.setAttribute("data-clicks", String(Number(button.getAttribute("data-clicks")) + 1));
        const until = performance.now() + blockForMs;
        while (performance.now() < until) {}
        if (!opens) return;
        button.setAttribute("aria-expanded", "true");
        panel.hidden = false;
      });
    }, drawing);
}

test("Details still opens when its click returns", async ({ page }) => {
  await drawDetails(page, { blockForMs: recoveringHoldMs });

  await expect(await openIssueDetails(page, fast)).toBeVisible();
});

// SLOW(>=2s): Its click holds the renderer past `fast`'s click bound and the probe after it.
test("Details reports the renderer stopped answering when its click wedges the page", async ({
  page,
}) => {
  await drawDetails(page, { blockForMs: wedgingHoldMs });

  await expect(openIssueDetails(page, fast)).rejects.toThrow("the renderer stopped answering");
});

// SLOW(>=2s): The click runs past `fast`'s completion bound, then its unchanged state is read for its judgment bound.
test("Details reports a responsive renderer when its click does not land", async ({ page }) => {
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

test("Details reports a completed click that leaves Details shut", async ({ page }) => {
  await drawDetails(page, { opens: false });

  await expect(openIssueDetails(page, fast)).rejects.toThrow("the renderer answered the click");
});

// SLOW(>=2s): A control disabled for two of `fast`'s click bounds and a second outlasts both attempts if the trial wait is removed.
test("Details keeps the normal actionability wait before bounding its click", async ({ page }) => {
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
test("Details probes a renderer that stops while verifying a completed click", async ({ page }) => {
  await drawDetails(page, { opens: false });
  const button = page.getByRole("button", { exact: true, name: "Details" });
  const click = button.click.bind(button);
  button.click = async (options) => {
    await click(options);
    if (options?.trial) return;
    void page
      .evaluate(
        (holdMs) => {
          const until = performance.now() + holdMs;
          while (performance.now() < until) {}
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

test("Details never retries a dispatched click with earlier visibility failures", async ({
  page,
}) => {
  await drawDetails(page, { opens: false });
  const button = page.getByRole("button", { exact: true, name: "Details" });
  const click = button.click.bind(button);
  button.click = async (options) => {
    await click(options);
    if (options?.trial) return;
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
  test(`Details retries only once when a pre-dispatch visibility failure ${scenario.name}`, async ({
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
test("Details bounds a click promise that ignores Playwright's deadline", async ({ page }) => {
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
test("Details reports a failed JavaScript probe without claiming the renderer answers", async ({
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
test("the generic click helper reports a renderer that stops answering", async ({ page }) => {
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

test("Details opens when its state arrives seconds after a completed click", async ({ page }) => {
  await drawDetails(page, { opens: false });
  const button = page.getByRole("button", { exact: true, name: "Details" });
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
test("Details reports a renderer that stopped answering before its click, before the action timeout", async ({
  page,
}, testInfo) => {
  await drawDetails(page);
  const button = page.getByRole("button", { exact: true, name: "Details" });
  const holdMs = fast.preflightWindowMs + fast.rendererProbeTimeoutMs + reportSlackMs + 500;
  await page.evaluate((ms) => {
    setTimeout(() => {
      const until = performance.now() + ms;
      while (performance.now() < until) {}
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

test("the generic click helper retries once when a pre-dispatch delay ends its click", async ({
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

test("the generic click helper never retries a dispatched click", async ({ page }) => {
  await drawDetails(page);
  const button = page.getByRole("button", { exact: true, name: "Details" });
  const click = button.click.bind(button);
  let attempts = 0;
  button.click = async (options) => {
    if (options?.trial) return click(options);
    attempts += 1;
    await click(options);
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
test("Details reports a renderer that stopped answering before its state is read, before the action timeout", async ({
  page,
}, testInfo) => {
  await drawDetails(page);
  const holdMs = fast.preflightWindowMs + fast.rendererProbeTimeoutMs + reportSlackMs + 500;
  await page.evaluate((ms) => {
    setTimeout(() => {
      const until = performance.now() + ms;
      while (performance.now() < until) {}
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
  test(`${helper} keeps its post-trial deadline when a held control's retry wedges the renderer`, async ({
    page,
  }, testInfo) => {
    await drawDetails(page, {
      blockForMs: fast.postTrialTimeoutMs - fast.clickActionTimeoutMs + 500,
    });
    const button = page.getByRole("button", { exact: true, name: "Details" });
    const click = button.click.bind(button);
    let trialPassedAt: number | undefined;
    let attempts = 0;
    button.click = async (options) => {
      if (!options?.trial) attempts += 1;
      if (attempts === 2) await button.evaluate((element) => element.removeAttribute("disabled"));
      await click(options);
      if (!options?.trial) return;
      trialPassedAt = Date.now();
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
    void evaluate((busyMs) => {
      const until = performance.now() + busyMs;
      while (performance.now() < until) {}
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
test("clickExpandedControl passes a held control that its retry opens in the last second before the post-trial deadline", async ({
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
      void evaluate((busyMs) => {
        const until = performance.now() + busyMs;
        while (performance.now() < until) {}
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

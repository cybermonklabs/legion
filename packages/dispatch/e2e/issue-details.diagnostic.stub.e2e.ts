/** @stack stub
 *  Exercises the Details helper's click diagnosis in a browser. Each row writes its own control
 *  with `page.setContent`, so it needs no recording, server response or seed; it tests normal
 *  opening, an unresponsive renderer, and delayed or completed clicks that leave Details shut. */
import { setTimeout as sleep } from "node:timers/promises";

import { errors, expect, type Page } from "@playwright/test";

import { expectTimeout } from "./expect-timeout";
import { openIssueDetails } from "./issue-details";
import { clickExpandedControl, clickWithRendererDiagnosis } from "./settled";
import { stubbed } from "./stub/stub-test";

// No row takes a `scene`, so no seed ever runs and no recording is read or written.
const test = stubbed(async () => ({}));

/** Draws a Details button and its panel as the issue header lays them out, with a click handler
 *  that holds the renderer for `blockForMs` and then opens the panel unless `opens` is false. */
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
        while (performance.now() < until) {
          // Deliberately block the renderer after Playwright dispatches the click.
        }
        if (!opens) return;
        button.setAttribute("aria-expanded", "true");
        panel.hidden = false;
      });
    }, drawing);
}

// SLOW(>=2s): A busy click handler recovers after 3 s, inside the 15 s click bound.
test("Details still opens when its click returns @pr", async ({ page }) => {
  await drawDetails(page, { blockForMs: 3_000 });

  await expect(await openIssueDetails(page)).toBeVisible();
});

// SLOW(>=2s): This row intentionally holds the page renderer until the helper's diagnostic bound ends.
test("Details reports the renderer stopped answering when its click wedges the page @pr", async ({
  page,
}) => {
  await drawDetails(page, { blockForMs: 50_000 });

  await expect(openIssueDetails(page)).rejects.toThrow("the renderer stopped answering");
});

// SLOW(>=2s): The click runs past its bound, then its unchanged state is read for the 15 s expect timeout.
test("Details reports a responsive renderer when its click does not land @pr", async ({ page }) => {
  await drawDetails(page, { opens: false });
  const button = page.getByRole("button", { exact: true, name: "Details" });
  const click = button.click.bind(button);
  button.click = async (options) => {
    await click(options);
    if (!options?.trial) await new Promise(() => {});
  };

  await expect(clickExpandedControl("Details", button, "open")).rejects.toThrow(
    "the renderer answers, but the click still did not land"
  );
});

// SLOW(>=2s): The completed click leaves Details shut, so its state is read for the 15 s expect timeout.
test("Details reports a completed click that leaves Details shut @pr", async ({ page }) => {
  await drawDetails(page, { opens: false });

  await expect(openIssueDetails(page)).rejects.toThrow("the renderer answered the click");
});

// SLOW(>=2s): A 35 s disabled control outlasts both bounded attempts if the trial wait is removed.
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
    expectTimeout * 2 + 5_000
  );

  await clickWithRendererDiagnosis("Details", button);
  await expect(page.getByTestId("issue-details")).toBeVisible();
  await expect(button).toHaveAttribute("data-clicks", "1");
});

// SLOW(>=2s): The renderer stops only after Playwright has completed the actual click.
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
      .evaluate(() => {
        const until = performance.now() + 25_000;
        while (performance.now() < until) {
          // Deliberately block the subsequent state read and renderer probe.
        }
      })
      .catch(() => undefined);
  };

  await expect(clickExpandedControl("Details", button, "open")).rejects.toThrow(
    "the renderer stopped answering"
  );
  await expect(button).toHaveAttribute("data-clicks", "1");
});

// SLOW(>=2s): The dispatched click leaves Details shut, so its state is read for the 15 s expect timeout.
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

  await expect(clickExpandedControl("Details", button, "open")).rejects.toThrow(
    "the renderer answers, but the click still did not land"
  );
  await expect(button).toHaveAttribute("data-clicks", "1");
});

for (const scenario of [
  { name: "recovers", failures: 1, dispatched: "1" },
  { name: "still fails", failures: 2, dispatched: "0" },
] as const) {
  // SLOW(>=2s): When both attempts fail, each timeout must exhaust its state check before retrying.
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

    const opening = clickExpandedControl("Details", button, "open");
    if (scenario.failures === 1) {
      await opening;
    } else {
      await expect(opening).rejects.toThrow("after one retry");
    }
    expect(attempts).toBe(2);
    await expect(button).toHaveAttribute("data-clicks", scenario.dispatched);
  });
}

// SLOW(>=2s): The click promise stays pending for the helper's 15 s completion bound.
test("Details bounds a click promise that ignores Playwright's deadline @pr", async ({ page }) => {
  await drawDetails(page);
  const button = page.getByRole("button", { exact: true, name: "Details" });
  const click = button.click.bind(button);
  const pending = Promise.withResolvers<void>().promise;
  button.click = async (options) => {
    await click(options);
    if (!options?.trial) await pending;
  };

  await clickExpandedControl("Details", button, "open");
  await expect(button).toHaveAttribute("data-clicks", "1");
  await expect(page.getByTestId("issue-details")).toBeVisible();
});

// SLOW(>=2s): The real click stays pending past its 15 s bound before its JavaScript probe fails.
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
    await expect(clickExpandedControl("Details", button, "open")).rejects.toThrow(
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

// SLOW(>=2s): A 3 s handler must pass; a renderer held for 50 s must fail before the action timeout.
test("the generic click helper reports a renderer that stops answering @pr", async ({ page }) => {
  await drawDetails(page, { blockForMs: 3_000 });
  const recovering = page.getByRole("button", { exact: true, name: "Details" });
  await clickWithRendererDiagnosis("Details", recovering);
  await expect(recovering).toHaveAttribute("data-clicks", "1");
  await expect(page.getByTestId("issue-details")).toBeVisible();

  await drawDetails(page, { blockForMs: 50_000 });
  const button = page.getByRole("button", { exact: true, name: "Details" });

  await expect(clickWithRendererDiagnosis("Details", button)).rejects.toThrow(
    "the renderer stopped answering"
  );
});

// SLOW(>=2s): The panel opens 3 s after a click that returned, while the renderer answers.
test("Details opens when its state arrives seconds after a completed click @pr", async ({
  page,
}) => {
  await drawDetails(page, { opens: false });
  const button = page.getByRole("button", { exact: true, name: "Details" });
  await button.evaluate((element) => {
    element.addEventListener("click", () => {
      setTimeout(() => {
        element.setAttribute("aria-expanded", "true");
        const panel = document.querySelector<HTMLElement>('[data-testid="issue-details"]');
        if (panel !== null) panel.hidden = false;
      }, 3_000);
    });
  });

  await expect(await openIssueDetails(page)).toBeVisible();
  await expect(button).toHaveAttribute("data-clicks", "1");
});

// SLOW(>=2s): The renderer stops answering before the click and stays stopped.
test("Details reports a renderer that stopped answering before its click, before the action timeout @pr", async ({
  page,
}) => {
  await drawDetails(page);
  const button = page.getByRole("button", { exact: true, name: "Details" });
  await page.evaluate(() => {
    setTimeout(() => {
      const until = performance.now() + 50_000;
      while (performance.now() < until) {
        // Deliberately hold the renderer before the helper's first read of the control.
      }
    }, 0);
  });

  const started = Date.now();
  await expect(clickExpandedControl("Details", button, "open")).rejects.toThrow(
    "the renderer stopped answering"
  );
  expect(Date.now() - started).toBeLessThan(45_000);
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

  await clickWithRendererDiagnosis("Details", button);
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

  await expect(clickWithRendererDiagnosis("Details", button)).rejects.toThrow(
    "the renderer answers, but the click did not finish"
  );
  expect(attempts).toBe(1);
  await expect(button).toHaveAttribute("data-clicks", "1");
});

// SLOW(>=2s): The renderer stops answering before the opener reads Details' state and stays stopped.
test("Details reports a renderer that stopped answering before its state is read, before the action timeout @pr", async ({
  page,
}) => {
  await drawDetails(page);
  await page.evaluate(() => {
    setTimeout(() => {
      const until = performance.now() + 50_000;
      while (performance.now() < until) {
        // Deliberately hold the renderer before the opener's first read of Details.
      }
    }, 0);
  });

  const started = Date.now();
  await expect(openIssueDetails(page)).rejects.toThrow(
    "the renderer stopped answering before its click"
  );
  expect(Date.now() - started).toBeLessThan(45_000);
});

// A held control, as `packages/design/src/components/held-press.ts` holds one while its write is
// out: actionable at its trial click, then disabled while the page answers, so the real click never
// finishes.
for (const helper of ["clickWithRendererDiagnosis", "clickExpandedControl"] as const) {
  // SLOW(>=2s): The real click runs to its bound before the helper names why it did not finish.
  test(`${helper} names a click that never finishes after its trial, before the action timeout @pr`, async ({
    page,
  }) => {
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
        ? clickWithRendererDiagnosis("Details", button)
        : clickExpandedControl("Details", button, "open")
    ).rejects.toThrow("the renderer answers, but the click");
    expect(Date.now() - started).toBeLessThan(45_000);
    await expect(button).toHaveAttribute("data-clicks", "0");
  });
}

for (const helper of ["clickWithRendererDiagnosis", "clickExpandedControl"] as const) {
  // SLOW(>=2s): A real 15 s pre-dispatch timeout precedes a retry whose handler holds the renderer for 50 s.
  test(`${helper} keeps its post-trial deadline when a held control's retry wedges the renderer @pr`, async ({
    page,
  }) => {
    await drawDetails(page, { blockForMs: 50_000 });
    const button = page.getByRole("button", { exact: true, name: "Details" });
    const click = button.click.bind(button);
    let trialPassedAt: number | undefined;
    let attempts = 0;
    button.click = async (options) => {
      if (!options?.trial) attempts += 1;
      await click(options);
      if (!options?.trial) return;
      trialPassedAt = Date.now();
      await button.evaluate((element) => {
        element.setAttribute("disabled", "");
        setTimeout(() => element.removeAttribute("disabled"), 16_000);
      });
    };

    await expect(
      helper === "clickWithRendererDiagnosis"
        ? clickWithRendererDiagnosis("Details", button)
        : clickExpandedControl("Details", button, "open")
    ).rejects.toThrow("the renderer stopped answering after its click did not finish");
    expect(trialPassedAt).toBeDefined();
    expect(Date.now() - (trialPassedAt ?? Number.NaN)).toBeLessThan(45_000);
    expect(attempts).toBe(2);
  });
}

// SLOW(>=2s): A held control's click times out twice around a 10 s renderer probe, and the helper fails at its 40 s post-trial deadline.
test("a held control with slow answering probes keeps the generic helper's post-trial deadline @pr", async ({
  page,
}) => {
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
    void evaluate(() => {
      const until = performance.now() + 10_000;
      while (performance.now() < until) {
        // The renderer is busy, but answers the queued probe inside its 15 s silence bound.
      }
    }).catch(() => undefined);
    const answer = await evaluate(...args);
    probeDurations.push(Date.now() - started);
    return answer;
  }) as Page["evaluate"];
  try {
    await expect(clickWithRendererDiagnosis("Details", button)).rejects.toThrow(
      /the renderer answers, but the click did not finish.*after one retry/
    );
    expect(trialPassedAt).toBeDefined();
    expect(Date.now() - (trialPassedAt ?? Number.NaN)).toBeLessThan(45_000);
    expect(probeDurations.length).toBeGreaterThan(0);
    for (const duration of probeDurations) {
      expect(duration).toBeGreaterThan(9_000);
      expect(duration).toBeLessThan(15_000);
    }
  } finally {
    page.evaluate = originalEvaluate;
  }
  await expect(button).toHaveAttribute("data-clicks", "0");
});

// SLOW(>=2s): The retry enables its held control 39.1 s after the trial and clicks it, under 1 s before the 40 s post-trial deadline.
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
      await sleep(trialPassedAt + 39_100 - Date.now());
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
      // 9 s of real renderer work ahead of the first probe after the trial starts the retry late
      // enough that the deadline, not the 15 s click bound, ends its budget, so the retry can
      // wait for the last second inside it.
      void evaluate(() => {
        const until = performance.now() + 9_000;
        while (performance.now() < until) {
          // The renderer is busy, but answers the queued probe inside its 15 s silence bound.
        }
      }).catch(() => undefined);
    }
    return evaluate(...args);
  }) as Page["evaluate"];
  try {
    await clickExpandedControl("Details", button, "open");
  } finally {
    page.evaluate = originalEvaluate;
  }
  await expect(button).toHaveAttribute("aria-expanded", "true");
  await expect(button).toHaveAttribute("data-clicks", "1");
});

import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { api } from "../../../api/client";
import type { ArtifactBlock } from "../../../api/types";
import { decision } from "../../decision-card/decision-fixture";
import { DESKTOP_WIDTH } from "../../margin/margin-fixture";
import { parseIssuePath } from "../../refs/page-routes";
import { decisionsRead, issueDetails } from "../decisions-filter/decisions-fixtures";
import { TWO_THREADS } from "../outline-fixtures";
import { ProvidersSlot } from "./providers";
import { StageSlot } from "./stage";
import { AppProviders, stubReads } from "./stage-fixtures";
import { ViewRowSlot } from "./view-row";

/**
 * The frame in which the view row and the view first draw (`first-frame.ts`, design part 5, "A
 * count that comes after the first paint"). Under Conversation and the filters the row draws its
 * controls in the frame in which the view's rows first draw, so neither draws before the other,
 * whichever reads the view's own body draws from: Spec's draws its statements from its own five
 * reads and would draw them with the issue's messages still out, which the row waits for with
 * every other read of the tree. Each case draws the page's own view row over its own stage, holds
 * the messages read out, and records what the page holds after every change to its DOM, which is
 * one commit of React's or the first of two: a state of the page that holds rows and no control,
 * or a control and no row, is a frame in which one drew before the other.
 */

const ISSUE = issueDetails();

/** A `requirement` block of the spec, as the blocks read answers it: a statement, which the Spec
 *  view draws as a row. */
function requirementBlock(id: string): ArtifactBlock {
  return {
    attributes: [],
    from: 0,
    id,
    references: { asks: 0, comments: 0 },
    to: 1,
    token: id,
    type: "requirement",
  };
}

/** The window as happy-dom draws it, whose width every media query of the page is answered from:
 *  the outline's own include a `not all and` that no stub reads. */
const testWindow = window as unknown as {
  happyDOM: { setViewport(size: { width: number }): void };
  innerWidth: number;
};

/** The view row over the stage at the address the router holds, under the page's own providers. */
function Page(): ReactNode {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  if (route === undefined) throw new Error(`${pathname} names no route`);
  return (
    <ProvidersSlot issue={ISSUE} route={route}>
      <ViewRowSlot issue={ISSUE} route={route} />
      <StageSlot issue={ISSUE} route={route} />
    </ProvidersSlot>
  );
}

let restore: () => void = () => {};

afterEach(() => restore());

/** What the page holds in one frame: the rows its view drew, the issue's own aside, and the
 *  controls its view row drew. */
interface Held {
  readonly controls: number;
  readonly rows: number;
}

function held(view: RenderResult): Held {
  return {
    controls: view.container.querySelectorAll("[data-filter-row] button").length,
    // The rows a view draws, as the view row's recorder counts them (`e2e/issue-page-views.ts`).
    rows: view.container.querySelectorAll(
      '[data-node-row]:not([data-node-type="issue"]), [data-plan-label]'
    ).length,
  };
}

test.each(["conversation", "spec", "verification", "plan", "decisions"] as const)(
  "under %s the view row and the view's first rows draw in one frame, once the last read of the tree has answered",
  async (preset) => {
    const reads = stubReads();
    const widthBefore = testWindow.innerWidth;
    testWindow.happyDOM.setViewport({ width: DESKTOP_WIDTH });
    // The messages read, held out until the case answers it; every other read answers at once.
    const messages = Promise.withResolvers<never[]>();
    reads.push(spyOn(api, "listIssueMessages").mockReturnValue(messages.promise as never));
    reads.push(
      spyOn(api, "getArtifactBlocks").mockImplementation(
        (id: string) =>
          Promise.resolve(
            id === "artifact-spec"
              ? [
                  requirementBlock("r1"),
                  requirementBlock("r2"),
                  { ...requirementBlock("t1"), type: "plan_task" },
                ]
              : []
          ) as never
      ),
      spyOn(api, "listComments").mockResolvedValue(TWO_THREADS as never),
      // A person's decision that restates no answer, which Decisions draws in a part of its own.
      spyOn(api, "getIssueDecisions").mockResolvedValue(
        decisionsRead([decision("d1", { kind: "person", waiting_review: false })])
      )
    );
    restore = () => {
      testWindow.happyDOM.setViewport({ width: widthBefore });
      for (const read of reads) read.mockRestore();
    };
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/${preset}`]}>
        <AppProviders client={client}>
          <Page />
        </AppProviders>
      </MemoryRouter>
    );
    const frames: Held[] = [];
    const observer = new MutationObserver(() => frames.push(held(view)));
    observer.observe(view.container, { characterData: true, childList: true, subtree: true });
    try {
      // Every read but the messages' has answered, and the page has had every commit it makes
      // for them: the view draws no row of its own and the row no control.
      await waitFor(() =>
        expect(
          client.isFetching({ queryKey: ["issue-messages", ISSUE.key] }),
          "the messages read"
        ).toBe(1)
      );
      await waitFor(() =>
        expect(client.isFetching(), "a read other than the messages' is out").toBe(1)
      );
      expect(held(view), "a row or a control drew with the messages read out").toEqual({
        controls: 0,
        rows: 0,
      });

      await act(async () => messages.resolve([]));
      await waitFor(() =>
        expect(held(view).controls, "the row drew no control").toBeGreaterThan(0)
      );
      expect(held(view).rows, "the view drew no row").toBeGreaterThan(0);
      expect(
        frames.filter(({ controls, rows }) => rows > 0 !== controls > 0),
        "a frame held rows and no control, or a control and no row"
      ).toEqual([]);
    } finally {
      observer.disconnect();
      messages.resolve([]);
      view.unmount();
    }
  }
);

import { expect, spyOn, test } from "bun:test";
import { act, render as renderAlone, waitFor } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import {
<<<<<<< db616a0bcd0d98aaca3948d8afaca4383c175885
  type ReactNode,
  type RefObject,
=======
  type ReactElement,
  type ReactNode,
>>>>>>> 1e738c0c6c4c3f242c259d56a37a986543453c16
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { focusPageMain } from "../../../lib/page-main";
import { KeymapProvider } from "../../shell/KeymapProvider";
import { landOnRow } from "../IssueTree";
import { presetPath } from "../issue-address";
import { NoTooltips } from "../NoTooltips";
import { framesByHand } from "../outline-fixtures";
import { CONTROL_LABELS } from "../page-words";
import { FAILED_READ_RETRY, TAB_STOP_ROW } from "../tree-focus";
import { useIssueKeymap } from "../useIssueKeymap";
import { FailedReadLine, useRetryFocus } from "./failed-read-line";
import { ViewStage } from "./stage";

const render = (page: ReactElement) => renderAlone(page, { wrapper: NoTooltips });

function blurWhenDisabled(): () => void {
  const fixup = new MutationObserver(() => {
    const focused = document.activeElement;
    if (focused instanceof HTMLButtonElement && focused.disabled) document.body.focus();
  });
  fixup.observe(document.body, { attributeFilter: ["disabled"], attributes: true, subtree: true });
  return () => fixup.disconnect();
}

async function frames(count: number): Promise<void> {
  for (let left = count; left > 0; left -= 1) {
    const { promise, resolve } = Promise.withResolvers<void>();
    requestAnimationFrame(() => resolve());
    await act(() => promise);
  }
}

function RunningAgainView({ asked }: { asked: () => void }): ReactNode {
  const [running, setRunning] = useState(false);
  return (
    <>
      <FailedReadLine
        message="Couldn't read the statements."
        onRetry={() => {
          asked();
          setRunning(true);
        }}
        retrying={running}
      />
      <div aria-label={CONTROL_LABELS.tree} role="tree" tabIndex={-1} />
    </>
  );
}

test("a failed read's Retry says it is unavailable and keeps its focus while its read runs again, and a press then asks nothing more", async () => {
  const user = userEvent.setup();
  const fixup = blurWhenDisabled();
  let asks = 0;
  const view = render(
    <ViewStage>
      <RunningAgainView
        asked={() => {
          asks += 1;
        }}
      />
    </ViewStage>
  );
  try {
    const retry = view.getByRole("button", { name: "Retry" }) as HTMLButtonElement;
    expect(retry.getAttribute("aria-busy"), "the Retry reads busy before it was pressed").toBe(
      null
    );
    await act(async () => retry.focus());
    await user.keyboard("{Enter}");
    expect(asks, "Enter on Retry did not ask the read again").toBe(1);
    await act(async () => {});
    expect(document.activeElement, "the read running again took the focus off its Retry").toBe(
      retry
    );
    expect(retry.disabled, "the Retry is disabled while its read runs again").toBe(false);
    expect(
      retry.getAttribute("aria-busy"),
      "the Retry does not read busy while its read runs again"
    ).toBe("true");
    expect(
      retry.getAttribute("aria-disabled"),
      "the Retry does not say that it takes no press while its read runs again"
    ).toBe("true");
    await user.keyboard("{Enter}");
    expect(asks, "a second press while the read runs asked it again").toBe(1);
  } finally {
    fixup();
    view.unmount();
  }
});

test("each failed read's line says its own words, and its Retry asks that read alone", async () => {
  const user = userEvent.setup();
  const asked: string[] = [];
  const view = render(
    <ViewStage>
      <FailedReadLine
        message="Couldn't read the statements."
        onRetry={() => asked.push("statements")}
        retrying={false}
      />
      <FailedReadLine
        message="Couldn't read the results."
        onRetry={() => asked.push("results")}
        retrying={false}
      />
      <div aria-label={CONTROL_LABELS.tree} role="tree" tabIndex={-1} />
    </ViewStage>
  );
  try {
    expect(
      view.getAllByRole("alert").map((alert) => alert.textContent),
      "a line did not say its read's words"
    ).toEqual(["Couldn't read the statements.", "Couldn't read the results."]);
    const [, results] = view.getAllByRole("button", { name: "Retry" });
    if (results === undefined) throw new Error("the second line drew no Retry");
    await user.click(results);
    expect(asked, "the results' Retry asked a read other than its own").toEqual(["results"]);
  } finally {
    view.unmount();
  }
});

function KeptLineView({ failure, retrying }: { failure?: number; retrying: boolean }): ReactNode {
  return (
    <ViewStage>
      <FailedReadLine
        {...(failure === undefined ? {} : { failure })}
        message="Couldn't read the statements."
        onRetry={() => undefined}
        retrying={retrying}
      />
      <div aria-label={CONTROL_LABELS.tree} role="tree" tabIndex={-1} />
    </ViewStage>
  );
}

test("a read that fails again while its line stays drawn says the failure again, and its Retry keeps the focus", async () => {
  const view = render(<KeptLineView retrying={false} />);
  try {
    const retry = view.getByRole("button", { name: "Retry" });
    const first = view.getByRole("alert");
    await act(async () => retry.focus());
    view.rerender(<KeptLineView retrying />);
    expect(view.getByRole("alert"), "the read running again said its failure again").toBe(first);
    view.rerender(<KeptLineView retrying={false} />);
    expect(
      view.getByRole("alert"),
      "the read failed again and the line kept the alert it drew for the first failure"
    ).not.toBe(first);
    expect(view.getByRole("button", { name: "Retry" }), "the second failure drew a new Retry").toBe(
      retry
    );
    expect(document.activeElement, "the second failure took the focus off the Retry").toBe(retry);
  } finally {
    view.unmount();
  }
});

test("a read that names its failures says each again while its line stays drawn, and its Retry keeps the focus", async () => {
  const view = render(<KeptLineView failure={1} retrying={false} />);
  try {
    const retry = view.getByRole("button", { name: "Retry" });
    const first = view.getByRole("alert");
    await act(async () => retry.focus());
    view.rerender(<KeptLineView failure={1} retrying />);
    expect(view.getByRole("alert"), "the read running again said its failure again").toBe(first);
    view.rerender(<KeptLineView failure={2} retrying={false} />);
    const second = view.getByRole("alert");
    expect(second, "the read's second failure kept the alert of its first").not.toBe(first);
    view.rerender(<KeptLineView failure={3} retrying={false} />);
    expect(
      view.getByRole("alert"),
      "the read's third failure, from a run the line never saw, kept the alert of its second"
    ).not.toBe(second);
    expect(view.getByRole("button", { name: "Retry" }), "a failure drew a new Retry").toBe(retry);
    expect(document.activeElement, "a failure took the focus off the Retry").toBe(retry);
  } finally {
    view.unmount();
  }
});

test("a line drawn not to speak carries no live role, and draws its words and Retry", () => {
  const words = "Couldn't read the statements.";
  const view = render(
    <FailedReadLine message={words} onRetry={() => undefined} retrying={false} speaks={false} />
  );
  try {
    expect(view.queryByRole("alert"), "a line drawn not to speak spoke").toBeNull();
    const line = view.getByText(words);
    expect(line, "a line drawn not to speak carries a live role").not.toHaveAttribute("role");
    expect(line, "a line drawn not to speak is a live region").not.toHaveAttribute("aria-live");
    expect(view.getByRole("button", { name: "Retry" }), "no Retry was drawn").toBeInTheDocument();
    view.rerender(<FailedReadLine message={words} onRetry={() => undefined} retrying={false} />);
    expect(view.getByText(words), "a line drawn as ever does not speak").toHaveAttribute(
      "role",
      "alert"
    );
  } finally {
    view.unmount();
  }
});

type Stands = "failed" | "out" | "answered";

function TwoReadsView({ results, statements }: { results: Stands; statements: Stands }): ReactNode {
  const answered = statements === "answered" && results === "answered";
  return (
    <>
      {statements === "failed" ? (
        <FailedReadLine
          message="Couldn't read the statements."
          onRetry={() => undefined}
          retrying={false}
        />
      ) : null}
      {results === "failed" ? (
        <FailedReadLine
          message="Couldn't read the results."
          onRetry={() => undefined}
          retrying={false}
        />
      ) : null}
      <div aria-label={CONTROL_LABELS.tree} role="tree" tabIndex={-1}>
        {answered ? (
          <>
            <div aria-level={1} role="treeitem" tabIndex={0}>
              The first statement.
            </div>
            <div aria-level={1} role="treeitem" tabIndex={-1}>
              The second statement.
            </div>
          </>
        ) : null}
      </div>
    </>
  );
}

test("a failed read's line that leaves with the focus in it gives the focus to what replaces it: the next failed read's Retry, or the view's first row", async () => {
  const drawn = (statements: Stands, results: Stands) => (
    <ViewStage>
      <TwoReadsView results={results} statements={statements} />
    </ViewStage>
  );

  (document.activeElement as HTMLElement | null)?.blur();
  const view = render(drawn("failed", "failed"));
  try {
    const [statements, results] = view.getAllByRole("button", { name: "Retry" });
    await waitFor(() => expect(document.activeElement).toBe(statements));
    view.rerender(drawn("answered", "failed"));
    await waitFor(() =>
      expect(
        document.activeElement,
        "the statements answered and their line left the focus elsewhere than the results' Retry"
      ).toBe(results)
    );
    view.rerender(drawn("answered", "answered"));
    await waitFor(() =>
      expect(
        document.activeElement,
        "the results answered and their line left the focus elsewhere than the view's first row"
      ).toBe(view.container.querySelector(TAB_STOP_ROW))
    );
  } finally {
    view.unmount();
  }

  (document.activeElement as HTMLElement | null)?.blur();
  const again = render(drawn("answered", "failed"));
  try {
    const retry = again.getByRole("button", { name: "Retry" });
    await waitFor(() => expect(document.activeElement).toBe(retry));
    again.rerender(drawn("answered", "out"));
    const tree = again.getByRole("tree", { name: CONTROL_LABELS.tree });
    await waitFor(() =>
      expect(
        document.activeElement,
        "the results' read out again left the focus elsewhere than the tree"
      ).toBe(tree)
    );
    again.rerender(drawn("answered", "answered"));
    await waitFor(() =>
      expect(
        document.activeElement,
        "the rows that came left the focus elsewhere than the view's first row"
      ).toBe(again.container.querySelector(TAB_STOP_ROW))
    );
  } finally {
    again.unmount();
  }
});

function RowsUnderLinesView({ first }: { first: boolean }): ReactNode {
  return (
    <ViewStage>
      {first ? (
        <FailedReadLine
          message="Couldn't read the statements."
          onRetry={() => undefined}
          retrying={false}
        />
      ) : null}
      <FailedReadLine
        message="Couldn't read the results."
        onRetry={() => undefined}
        retrying={false}
      />
      <div aria-label={CONTROL_LABELS.tree} role="tree" tabIndex={-1}>
        <div aria-level={1} role="treeitem" tabIndex={0}>
          The first statement.
        </div>
      </div>
    </ViewStage>
  );
}

test("a failed read's line that leaves over drawn rows gives the focus to the next failed read's Retry, not the first row", async () => {
  (document.activeElement as HTMLElement | null)?.blur();
  const view = render(<RowsUnderLinesView first />);
  try {
    const [statements, results] = view.getAllByRole("button", { name: "Retry" });
    await act(async () => statements?.focus());
    view.rerender(<RowsUnderLinesView first={false} />);
    await waitFor(() =>
      expect(
        document.activeElement,
        "the statements' line left the focus elsewhere than the results' Retry"
      ).toBe(results)
    );
  } finally {
    view.unmount();
  }
});

function FocusingView({ answered }: { answered: boolean }): ReactNode {
  const control = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => {
    if (answered) control.current?.focus();
  }, [answered]);
  return (
    <ViewStage>
      {answered ? (
        <button ref={control} type="button">
          A control the view focuses
        </button>
      ) : (
        <FailedReadLine
          message="Couldn't read the statements."
          onRetry={() => undefined}
          retrying={false}
        />
      )}
      <div aria-label={CONTROL_LABELS.tree} role="tree" tabIndex={-1}>
        {answered ? (
          <div aria-level={1} role="treeitem" tabIndex={0}>
            The first statement.
          </div>
        ) : null}
      </div>
    </ViewStage>
  );
}

test("a focus the view puts on a control in the render its failed read's line leaves stays on that control", async () => {
  (document.activeElement as HTMLElement | null)?.blur();
  const view = render(<FocusingView answered={false} />);
  try {
    const retry = view.getByRole("button", { name: "Retry" });
    await waitFor(() => expect(document.activeElement).toBe(retry));
    view.rerender(<FocusingView answered />);
    const control = view.getByRole("button", { name: "A control the view focuses" });
    await frames(2);
    expect(
      document.activeElement,
      "the line that left took the focus off the control the view focused in that render"
    ).toBe(control);
  } finally {
    view.unmount();
  }
});

function CardAfterRetryView({
  answered,
  card,
  held,
}: {
  answered: boolean;
  card: boolean;
  held: RefObject<AbortController | undefined>;
}): ReactNode {
  const [acts, arm] = useRetryFocus("the address");
  const [asked, setAsked] = useState(false);
  const drawn = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    if (card && drawn.current !== null) {
      landOnRow(drawn.current, held, undefined, acts?.current?.signal);
    }
  }, [acts, card, held]);
  return (
    <main>
      <button type="button">A control that stays</button>
      {answered ? null : (
        <FailedReadLine
          message="Couldn't read the comment's place."
          onRetry={() => {
            arm();
            setAsked(true);
          }}
          retrying={asked}
        />
      )}
      {card ? (
        <div ref={drawn} tabIndex={-1}>
          The comment's card.
        </div>
      ) : null}
    </main>
  );
}

async function retryThenCard(
  drawn: "after the line" | "with the line's end",
  between?: string
): Promise<{ readonly card: boolean; readonly stays: boolean }> {
  (document.activeElement as HTMLElement | null)?.blur();
  const user = userEvent.setup();
  const held: { current: AbortController | undefined } = { current: undefined };
  const view = render(<CardAfterRetryView answered={false} card={false} held={held} />);
  try {
    const stays = view.getByRole("button", { name: "A control that stays" });
    await user.click(view.getByRole("button", { name: "Retry" }));
    view.rerender(
      <CardAfterRetryView answered card={drawn === "with the line's end"} held={held} />
    );
    if (drawn === "after the line") {
      await waitFor(() => expect(document.activeElement).toBe(stays));
      if (between !== undefined) await user.keyboard(between);
      view.rerender(<CardAfterRetryView answered card held={held} />);
    }
    await frames(4);
    const focused = document.activeElement;
    return { card: focused === view.getByText("The comment's card."), stays: focused === stays };
  } finally {
    held.current?.abort();
    view.unmount();
  }
}

test.each(["after the line", "with the line's end"] as const)(
  "a card drawn %s takes the focus that the pressed Retry's line gave to a control that stays",
  async (drawn) => {
    expect(await retryThenCard(drawn)).toEqual({ card: true, stays: false });
  }
);

test("a key pressed between the end of the line and the card keeps the focus from the card", async () => {
  expect(await retryThenCard("after the line", "{Shift}")).toEqual({ card: false, stays: true });
});

const ISSUE = "CORE-1";

function RefusedTreeView({ late }: { late: boolean }): ReactNode {
  const [refused, setRefused] = useState(!late);
  useEffect(() => {
    if (!late) return;
    const failed = window.setTimeout(() => setRefused(true), 40);
    return () => window.clearTimeout(failed);
  }, [late]);
  return (
    <>
      {refused ? (
        <FailedReadLine
          message="Couldn't read the checks."
          onRetry={() => undefined}
          retrying={false}
        />
      ) : null}
      <div aria-label={CONTROL_LABELS.tree} role="tree" tabIndex={-1} />
    </>
  );
}

function ChordPage({ late, landing = false }: { late: boolean; landing?: boolean }): ReactNode {
  useIssueKeymap(ISSUE);
  const { pathname } = useLocation();
  return (
    <>
      <button type="button">Elsewhere</button>
      {pathname === presetPath(ISSUE, "verification") ? (
        landing ? (
          <div aria-label={CONTROL_LABELS.tree} hidden role="tree" tabIndex={-1}>
            <button data-node-row="" tabIndex={0} type="button">
              Drawn row
            </button>
          </div>
        ) : (
          <ViewStage>
            <RefusedTreeView late={late} />
          </ViewStage>
        )
      ) : null}
    </>
  );
}

test("the chord that opens a view with no row reaches its failed read's Retry from anywhere on the page", async () => {
  const user = userEvent.setup();
  for (const from of ["a control elsewhere", "the page's body"] as const) {
    for (const late of [false, true]) {
      const page = render(
        <MemoryRouter initialEntries={[presetPath(ISSUE, "conversation")]}>
          <KeymapProvider>
            <ChordPage late={late} />
          </KeymapProvider>
        </MemoryRouter>
      );
      try {
        if (from === "the page's body") (document.activeElement as HTMLElement | null)?.blur();
        else await act(async () => page.getByRole("button", { name: "Elsewhere" }).focus());
        await user.keyboard("tk");
        const retry = await page.findByRole("button", { name: "Retry" });
        const said = `t k from ${from}, with the read refused ${late ? "after" : "before"} the chord reached the tree, left the focus elsewhere than the Retry`;
        await waitFor(() => expect(document.activeElement, said).toBe(retry));
        await frames(3);
        expect(document.activeElement, said).toBe(retry);
      } finally {
        page.unmount();
      }
    }
  }
});

test("the chord that opens a view with no row brings its failed read's Retry on screen in the next frame", async () => {
  const user = userEvent.setup();
  const boxes = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    return this.matches(FAILED_READ_RETRY) ? new DOMRect(0, -100, 80, 24) : new DOMRect();
  });
  const scrolled = spyOn(window, "scrollBy").mockImplementation(() => {});
  const page = render(
    <MemoryRouter initialEntries={[presetPath(ISSUE, "conversation")]}>
      <KeymapProvider>
        <ChordPage late={false} />
      </KeymapProvider>
    </MemoryRouter>
  );
  try {
    await act(async () => page.getByRole("button", { name: "Elsewhere" }).focus());
    await user.keyboard("tk");
    const retry = await page.findByRole("button", { name: "Retry" });
    await waitFor(() => expect(document.activeElement).toBe(retry));
    await frames(2);
    expect(scrolled, "the Retry the chord reached was left above the screen").toHaveBeenCalledWith(
      0,
      -108
    );
  } finally {
    page.unmount();
    boxes.mockRestore();
    scrolled.mockRestore();
  }
});

function RefusedViewPage({ drawn, late }: { drawn: boolean; late: boolean }): ReactNode {
  return (
    <>
      <button type="button">Elsewhere</button>
      {drawn ? (
        <ViewStage>
          <RefusedTreeView late={late} />
        </ViewStage>
      ) : null}
    </>
  );
}

const MOVES = ["a press on the tree", "a screen reader's cursor"] as const;

async function moveOnto(
  tree: HTMLElement,
  move: (typeof MOVES)[number],
  user: UserEvent
): Promise<void> {
  if (move === "a press on the tree") await user.click(tree);
  else await act(async () => tree.focus());
}

test("a focus the reader moves off a failed read's Retry onto the view's tree stays on the tree", async () => {
  const user = userEvent.setup();
  for (const move of MOVES) {
    const page = render(<RefusedViewPage drawn={false} late={false} />);
    try {
      const elsewhere = page.getByRole("button", { name: "Elsewhere" });
      await act(async () => elsewhere.focus());
      page.rerender(<RefusedViewPage drawn late={false} />);
      const retry = page.getByRole("button", { name: "Retry" });
      const tree = page.getByRole("tree", { name: CONTROL_LABELS.tree });
      await user.tab();
      expect(document.activeElement, "Tab from the control elsewhere left the Retry").toBe(retry);
      await moveOnto(tree, move, user);
      await frames(3);
      expect(
        document.activeElement,
        `${move} moved the focus off the Retry onto the tree, and the stage took it back`
      ).toBe(tree);
      await act(async () => elsewhere.focus());
      await act(async () => tree.focus());
      await waitFor(() =>
        expect(
          document.activeElement,
          "a focus on the tree from the control elsewhere left the focus elsewhere than the Retry"
        ).toBe(retry)
      );
    } finally {
      page.unmount();
    }
  }
});

test("a focus the reader moves onto the view's tree, a frame after the stage gave its Retry the focus, stays on the tree", async () => {
  const user = userEvent.setup();
  for (const move of MOVES) {
    (document.activeElement as HTMLElement | null)?.blur();
    const page = render(<RefusedViewPage drawn late={false} />);
    try {
      const retry = page.getByRole("button", { name: "Retry" });
      await waitFor(() => expect(document.activeElement).toBe(retry));
      await frames(1);
      const tree = page.getByRole("tree", { name: CONTROL_LABELS.tree });
      await moveOnto(tree, move, user);
      await frames(3);
      expect(
        document.activeElement,
        `${move} a frame after the stage gave the Retry the focus moved it onto the tree, and the stage took it back`
      ).toBe(tree);
    } finally {
      page.unmount();
    }
  }
});

test("a view turned off before the frame after it placed the focus focuses nothing in that frame", async () => {
  (document.activeElement as HTMLElement | null)?.blur();
  const page = render(<RefusedViewPage drawn late={false} />);
  const retry = page.getByRole("button", { name: "Retry" });
  const focused = spyOn(retry, "focus");
  try {
    expect(document.activeElement, "the view gave its Retry no focus").toBe(retry);
    page.rerender(<RefusedViewPage drawn={false} late={false} />);
    await frames(1);
    expect(
      focused,
      "the frame after the stage placed the focus focused the Retry of a view no longer drawn"
    ).not.toHaveBeenCalled();
  } finally {
    focused.mockRestore();
    page.unmount();
  }
});

test("a focus on a view's tree that draws rows stays on the tree, from outside the view too", async () => {
  const user = userEvent.setup();
  const page = render(
    <>
      <button type="button">Elsewhere</button>
      <ViewStage>
        <TwoReadsView results="answered" statements="answered" />
      </ViewStage>
    </>
  );
  try {
    const tree = page.getByRole("tree", { name: CONTROL_LABELS.tree });
    await act(async () => page.getByRole("button", { name: "Elsewhere" }).focus());
    await user.click(tree);
    await frames(3);
    expect(
      document.activeElement,
      "a press on the tree from a control outside the view moved the focus off the tree"
    ).toBe(tree);
  } finally {
    page.unmount();
  }
});

test("a view opened from another page gives its failed read's Retry the focus the app put on what holds the view", async () => {
  for (const late of [false, true]) {
    const page = render(<RefusedViewPage drawn={false} late={late} />);
    try {
      const { container } = page;
      container.tabIndex = -1;
      await act(async () => container.focus());
      expect(document.activeElement).toBe(container);
      page.rerender(<RefusedViewPage drawn late={late} />);
      const retry = await page.findByRole("button", { name: "Retry" });
      await waitFor(() =>
        expect(
          document.activeElement,
          `the view, with its read refused ${late ? "after" : "as"} it mounted, left the focus on what holds it`
        ).toBe(retry)
      );
    } finally {
      page.unmount();
    }
  }
});

function PageChangeMain({ children }: { children: ReactNode }): ReactNode {
  const main = useRef<HTMLElement>(null);
  useEffect(() => {
    focusPageMain(main.current);
  }, []);
  return (
    <main ref={main} tabIndex={-1}>
      {children}
    </main>
  );
}

test("a view that draws its failed read's Retry in the commit its page mounts in takes back the focus the app puts on its main element", async () => {
  (document.activeElement as HTMLElement | null)?.blur();
  const page = render(
    <PageChangeMain>
      <ViewStage>
        <RefusedTreeView late={false} />
      </ViewStage>
    </PageChangeMain>
  );
  try {
    expect(
      document.activeElement,
      "the app's main element did not take the focus after the stage placed it"
    ).toBe(page.getByRole("main"));
    await frames(1);
    expect(
      document.activeElement,
      "the view drew its Retry as its page mounted, and left the focus on the app's main element"
    ).toBe(page.getByRole("button", { name: "Retry" }));
  } finally {
    page.unmount();
  }
});

test("a view that draws its rows in the commit its page mounts in takes back the focus the app puts on its main element", async () => {
  (document.activeElement as HTMLElement | null)?.blur();
  const page = render(
    <PageChangeMain>
      <ViewStage>
        <TwoReadsView results="answered" statements="answered" />
      </ViewStage>
    </PageChangeMain>
  );
  try {
    expect(
      document.activeElement,
      "the app's main element did not take the focus after the stage placed it"
    ).toBe(page.getByRole("main"));
    await frames(1);
    expect(
      document.activeElement,
      "the view drew its rows as its page mounted, and left the focus on the app's main element"
    ).toBe(page.container.querySelector(TAB_STOP_ROW));
  } finally {
    page.unmount();
  }
});

test.each(["reader act", "unrelated focus loss", "no later act"] as const)(
  "the view chord's reachPart retry respects a %s",
  async (after) => {
    const held = framesByHand();
    const page = render(
      <MemoryRouter initialEntries={[presetPath(ISSUE, "conversation")]}>
        <KeymapProvider>
          <ChordPage landing late={false} />
        </KeymapProvider>
      </MemoryRouter>
    );
    const controls = render(
      <div>
        <button type="button">Another control</button>
      </div>
    );
    try {
      const source = page.getByRole("button", { name: "Elsewhere" });
      act(() => source.focus());
      await userEvent.keyboard("tk");
      const tree = page.container.querySelector<HTMLElement>('[role="tree"]');
      if (tree === null) throw new Error("the view chord drew no tree");
      expect(tree).toHaveAttribute("hidden");
      expect(held.asked()).toHaveLength(1);
      await held.run();
      expect(held.asked()).toHaveLength(1);
      if (after === "reader act") {
        act(() => window.dispatchEvent(new WheelEvent("wheel")));
      } else if (after === "unrelated focus loss") {
        const elsewhere = controls.getByRole("button", { name: "Another control" });
        act(() => elsewhere.focus());
        expect(elsewhere).toHaveFocus();
        elsewhere.remove();
        expect(document.body).toHaveFocus();
      }
      tree.hidden = false;
      await held.run();
      expect(document.activeElement, "reachPart ignored the chord's focus watch").toBe(
        after === "no later act"
          ? page.getByRole("button", { name: "Drawn row" })
          : after === "reader act"
            ? source
            : document.body
      );
    } finally {
      page.unmount();
      controls.unmount();
      held.restore();
    }
  }
);

import { expect, spyOn, test } from "bun:test";
import { Dialog, DialogPopup, type DialogProps } from "@legion/design/components/Dialog";
import { dialogOpen, isInnermostDialog } from "@legion/design/components/dialog-stack";
import { PanelTrigger } from "@legion/design/components/PanelTrigger";
import { useCloseOnNavigation } from "@legion/design/hooks/useCloseOnNavigation";
import { useMediaQuery } from "@legion/design/hooks/useMediaQuery";
import { KeymapProvider } from "@legion/design/shell/KeymapProvider";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, StrictMode, useState } from "react";
import { MemoryRouter, useLocation, useNavigate } from "react-router-dom";

function Sheet({
  label,
  onClose,
  open,
  children,
  keepMounted = false,
  restoreFocusTo,
  tabIndex,
}: {
  label: string;
  onClose: () => void;
  open: boolean;
  children?: ReactNode;
  keepMounted?: boolean;
  restoreFocusTo?: DialogProps["restoreFocusTo"];
  tabIndex?: number;
}) {
  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        if (!next) onClose();
      }}
      restoreFocusTo={restoreFocusTo}
    >
      <DialogPopup aria-label={label} keepMounted={keepMounted} tabIndex={tabIndex}>
        <button type="button">{`First control of ${label}`}</button>
        {children}
      </DialogPopup>
    </Dialog>
  );
}

test("Escape immediately after opening closes a controlled modal once", async () => {
  const user = userEvent.setup();
  const reasons: string[] = [];
  function Page() {
    const [open, setOpen] = useState(false);
    return (
      <>
        <button type="button" onClick={() => setOpen(true)}>
          Open
        </button>
        <Dialog
          open={open}
          onOpenChange={(next, details) => {
            reasons.push(details.reason);
            setOpen(next);
          }}
        >
          <DialogPopup aria-label="Sheet">
            <p>body</p>
            <button type="button">Inside</button>
          </DialogPopup>
        </Dialog>
      </>
    );
  }
  const view = render(
    <KeymapProvider>
      <Page />
    </KeymapProvider>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Open" }));
    expect(dialogOpen()).toBe(true);
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(reasons).toEqual(["escape-key"]);
    expect(dialogOpen()).toBe(false);
    expect(screen.getByRole("button", { name: "Open" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

for (const nested of [true, false]) {
  test(`Escape closes only the topmost ${nested ? "nested" : "sibling"} controlled dialog`, async () => {
    const user = userEvent.setup();
    const closed = { outer: 0, inner: 0 };
    const page = (withInner: boolean) => {
      const inner = withInner ? (
        <Sheet
          label="Inner"
          open
          onClose={() => {
            closed.inner += 1;
          }}
        />
      ) : null;
      return (
        <KeymapProvider>
          <Sheet
            label="Outer"
            open
            onClose={() => {
              closed.outer += 1;
            }}
          >
            {nested ? inner : null}
          </Sheet>
          {nested ? null : inner}
        </KeymapProvider>
      );
    };
    const view = render(page(nested));
    if (!nested) {
      // A sibling opens over the open dialog, as the Inbox drawer opens over the phone nav sheet.
      await waitFor(() =>
        expect(screen.getByRole("button", { name: "First control of Outer" })).toHaveFocus()
      );
      view.rerender(page(true));
      await waitFor(() => expect(screen.queryByRole("dialog", { name: "Outer" })).toBeNull());
    }
    try {
      await user.keyboard("{Escape}");
      expect(closed).toEqual({ outer: 0, inner: 1 });
      expect(isInnermostDialog(screen.getByRole("dialog", { name: "Inner" }))).toBe(true);
      await user.click(screen.getByRole("button", { name: "First control of Inner" }));
      await user.keyboard("{Escape}");
      expect(closed).toEqual({ outer: 0, inner: 2 });
    } finally {
      view.unmount();
    }
  });
}

function ControlUnderADialog({ onPress }: { onPress: () => void }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button
        type="button"
        onClick={onPress}
        onKeyDown={(event) => {
          if (event.key === "R") setOpen(true);
        }}
      >
        Approve
      </button>
      <Sheet label="Request changes" open={open} onClose={() => setOpen(false)}>
        <p>Words of the dialog</p>
        <textarea aria-label="Reason" />
      </Sheet>
    </>
  );
}

for (const shiftTab of [false, true]) {
  test(`native keys immediately after opening stay inside the dialog${shiftTab ? " after Shift+Tab" : ""}`, async () => {
    const user = userEvent.setup();
    let pressed = 0;
    const view = render(
      <KeymapProvider>
        <ControlUnderADialog
          onPress={() => {
            pressed += 1;
          }}
        />
      </KeymapProvider>
    );
    try {
      await user.tab();
      await user.keyboard("R");
      const dialog = screen.getByRole("dialog", { name: "Request changes" });
      expect(dialog.contains(document.activeElement)).toBe(true);
      if (shiftTab) {
        await user.tab({ shift: true });
        expect(screen.getByRole("textbox", { name: "Reason" })).toHaveFocus();
        await user.keyboard(" ");
      } else {
        await user.keyboard(" a{Enter}");
      }
      expect(pressed).toBe(0);
      expect(dialog.contains(document.activeElement)).toBe(true);
    } finally {
      view.unmount();
    }
  });
}

test("opening focuses the first control and a prose press activates nothing behind the modal", async () => {
  const user = userEvent.setup();
  let pressed = 0;
  const view = render(
    <KeymapProvider>
      <ControlUnderADialog
        onPress={() => {
          pressed += 1;
        }}
      />
    </KeymapProvider>
  );
  try {
    await user.tab();
    await user.keyboard("R");
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "First control of Request changes" })).toHaveFocus()
    );
    await user.click(screen.getByText("Words of the dialog"));
    expect(screen.getByRole("dialog").contains(document.activeElement)).toBe(true);
    await user.keyboard(" ");
    expect(pressed).toBe(0);
  } finally {
    view.unmount();
  }
});

test("Tab wraps through summary while skipping disabled and tabindex -1 controls", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <Sheet label="Settings" onClose={() => {}} open>
        <details>
          <summary>More settings</summary>
          <p>Words of the disclosure</p>
        </details>
        <button type="button" tabIndex={-1}>
          Out of the Tab order
        </button>
        <button type="button" disabled>
          Disabled
        </button>
        <details>
          <summary tabIndex={-1}>Disclosure outside the Tab order</summary>
          <p>Words outside the Tab order</p>
        </details>
      </Sheet>
      <button type="button">Behind the dialog</button>
    </KeymapProvider>
  );
  const summary = screen.getByText("More settings");
  // Happy DOM omits the native summary's implicit Tab stop.
  Object.defineProperty(summary, "tabIndex", {
    configurable: true,
    get: () =>
      summary.hasAttribute("tabindex")
        ? Reflect.get(HTMLElement.prototype, "tabIndex", summary)
        : 0,
    set: (value: number) => {
      Reflect.set(HTMLElement.prototype, "tabIndex", value, summary);
    },
  });
  try {
    const first = screen.getByRole("button", { name: "First control of Settings" });
    await waitFor(() => expect(first).toHaveFocus());
    await user.tab();
    expect(screen.getByText("More settings")).toHaveFocus();
    await user.tab();
    expect(first).toHaveFocus();
    await user.tab({ shift: true });
    expect(screen.getByText("More settings")).toHaveFocus();
    await user.tab({ shift: true });
    expect(first).toHaveFocus();
  } finally {
    view.unmount();
    Reflect.deleteProperty(summary, "tabIndex");
  }
});

function AutofocusedStatusList() {
  const [open, setOpen] = useState(true);
  return (
    <PanelTrigger label="Status" open={open} onOpenChange={setOpen}>
      {() => (
        <>
          <button type="button">Open</button>
          {/* biome-ignore lint/a11y/noAutofocus: exercises a field that takes focus while its portal mounts. */}
          <input aria-label="Status words" autoFocus />
        </>
      )}
    </PanelTrigger>
  );
}

function SheetThatOpensAnother({
  staysMounted,
  withInner = false,
  withList = false,
  onMenu = () => {},
  restoreFocusTo,
}: {
  staysMounted: boolean;
  withInner?: boolean;
  withList?: boolean;
  onMenu?: () => void;
  restoreFocusTo?: DialogProps["restoreFocusTo"];
}) {
  const [sheet, setSheet] = useState(false);
  const [search, setSearch] = useState(false);
  const [inner, setInner] = useState(false);
  return (
    <>
      <button
        type="button"
        onClick={() => {
          onMenu();
          setSheet(true);
        }}
      >
        Menu
      </button>
      <Dialog open={sheet} onOpenChange={setSheet} restoreFocusTo={restoreFocusTo}>
        <DialogPopup aria-label="Sheet" keepMounted={staysMounted}>
          <button
            type="button"
            onClick={() => {
              setSheet(false);
              setSearch(true);
              setInner(withInner);
            }}
          >
            Search
          </button>
        </DialogPopup>
      </Dialog>
      <Sheet label="Search" open={search} onClose={() => setSearch(false)}>
        <Sheet label="Inner" open={search && inner} onClose={() => setInner(false)} />
        {withList ? <AutofocusedStatusList /> : null}
      </Sheet>
    </>
  );
}

for (const staysMounted of [false, true]) {
  for (const withInner of [false, true]) {
    test(`a replacement ${withInner ? "nested pair" : "dialog"} keeps focus and returns to the first opener (${staysMounted ? "mounted" : "removed"} old sheet)`, async () => {
      const user = userEvent.setup();
      let menus = 0;
      const view = render(
        <KeymapProvider>
          <SheetThatOpensAnother
            staysMounted={staysMounted}
            withInner={withInner}
            onMenu={() => {
              menus += 1;
            }}
          />
        </KeymapProvider>
      );
      try {
        const menu = screen.getByRole("button", { name: "Menu" });
        await user.click(menu);
        await user.click(screen.getByRole("button", { name: "Search" }));
        expect(screen.queryByRole("dialog", { name: "Sheet" })).toBeNull();
        const label = withInner ? "Inner" : "Search";
        expect(screen.getByRole("dialog", { name: label }).contains(document.activeElement)).toBe(
          true
        );
        await user.keyboard(" ");
        expect(menus).toBe(1);
        if (withInner) {
          await user.keyboard("{Escape}");
          expect(screen.getByRole("button", { name: "First control of Search" })).toHaveFocus();
        }
        await user.keyboard("{Escape}");
        expect(screen.queryByRole("dialog", { name: "Search" })).toBeNull();
        expect(menu).toHaveFocus();
      } finally {
        view.unmount();
      }
    });
  }
}

function NestedPair({
  children,
  outerControl = true,
  withMiddle = false,
  childComponent = false,
  outerTabIndex,
}: {
  children?: ReactNode;
  outerControl?: boolean;
  withMiddle?: boolean;
  childComponent?: boolean;
  outerTabIndex?: number;
}) {
  const [outer, setOuter] = useState(false);
  const [middle, setMiddle] = useState(false);
  const [inner, setInner] = useState(false);
  const content = childComponent ? (
    <ChildDialog label="Inner">{children}</ChildDialog>
  ) : (
    <Sheet label="Inner" open={inner} onClose={() => setInner(false)}>
      {children}
    </Sheet>
  );
  return (
    <>
      <button
        type="button"
        onClick={() => {
          setOuter(true);
          setMiddle(withMiddle);
          setInner(true);
        }}
      >
        Opener
      </button>
      <Dialog open={outer} onOpenChange={setOuter}>
        <DialogPopup aria-label="Outer" tabIndex={outerTabIndex}>
          <p>Words of Outer</p>
          {outerControl ? <button type="button">First control of Outer</button> : null}
          {withMiddle ? (
            <Sheet label="Middle" open={middle} onClose={() => setMiddle(false)}>
              {content}
            </Sheet>
          ) : outer ? (
            content
          ) : null}
        </DialogPopup>
      </Dialog>
    </>
  );
}

function ChildDialog({
  children,
  label,
  opener,
}: {
  children?: ReactNode;
  label: string;
  opener?: string;
}) {
  const [open, setOpen] = useState(opener === undefined);
  return (
    <>
      {opener ? (
        <button type="button" onClick={() => setOpen(true)}>
          {opener}
        </button>
      ) : null}
      <Sheet label={label} open={open} onClose={() => setOpen(false)}>
        {children}
      </Sheet>
    </>
  );
}

for (const childComponent of [false, true]) {
  for (const withList of [false, true]) {
    for (const closeImmediately of [false, true]) {
      test(`nested dialogs return in order (${childComponent ? "child component" : "one component"}, ${withList ? "autofocused portal" : "own control"}, ${closeImmediately ? "immediate" : "after typing"} close)`, async () => {
        const user = userEvent.setup();
        const view = render(
          <KeymapProvider>
            <NestedPair childComponent={childComponent}>
              {withList ? <AutofocusedStatusList /> : <textarea aria-label="Inner draft" />}
            </NestedPair>
          </KeymapProvider>
        );
        try {
          const opener = screen.getByRole("button", { name: "Opener" });
          await user.click(opener);
          if (withList) {
            const box = screen.getByRole("textbox", { name: "Status words" });
            expect(box).toHaveFocus();
            expect(screen.getByRole("dialog", { name: "Status" }).parentElement).not.toBe(
              screen.getByRole("dialog", { name: "Inner" })
            );
            if (!closeImmediately) await user.keyboard("draft");
            expect(box).toHaveValue(closeImmediately ? "" : "draft");
            await user.keyboard("{Escape}");
            expect(screen.queryByRole("dialog", { name: "Status" })).toBeNull();
            expect(screen.getByRole("button", { name: "Status" })).toHaveFocus();
          } else if (!closeImmediately) {
            await user.click(screen.getByRole("textbox", { name: "Inner draft" }));
            await user.keyboard("draft");
            expect(screen.getByRole("textbox", { name: "Inner draft" })).toHaveValue("draft");
          }
          await user.keyboard("{Escape}");
          expect(screen.queryByRole("dialog", { name: "Inner" })).toBeNull();
          expect(screen.getByRole("button", { name: "First control of Outer" })).toHaveFocus();
          await user.click(screen.getByText("Words of Outer"));
          await user.keyboard("{Escape}");
          expect(screen.queryByRole("dialog", { name: "Outer" })).toBeNull();
          expect(opener).toHaveFocus();
        } finally {
          view.unmount();
        }
      });
    }
  }
}

test("an outer dialog with no controls gets focus back on its own frame", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <NestedPair outerControl={false} />
    </KeymapProvider>
  );
  try {
    const opener = screen.getByRole("button", { name: "Opener" });
    await user.click(opener);
    await user.keyboard("{Escape}");
    expect(screen.getByRole("dialog", { name: "Outer" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(opener).toHaveFocus();
  } finally {
    view.unmount();
  }
});

for (const child of [false, true]) {
  test(`three nested dialogs and the innermost list return to the nearest owner (${child ? "child" : "one"} component)`, async () => {
    const user = userEvent.setup();
    const view = render(
      <KeymapProvider>
        <NestedPair withMiddle={!child}>
          {child ? (
            <ChildDialog label="Innermost">
              <AutofocusedStatusList />
            </ChildDialog>
          ) : (
            <AutofocusedStatusList />
          )}
        </NestedPair>
      </KeymapProvider>
    );
    try {
      await user.click(screen.getByRole("button", { name: "Opener" }));
      expect(screen.getByRole("textbox", { name: "Status words" })).toHaveFocus();
      await user.keyboard("{Escape}");
      expect(screen.getByRole("button", { name: "Status" })).toHaveFocus();
      for (const [closing, next] of child
        ? [
            ["Innermost", "Inner"],
            ["Inner", "Outer"],
          ]
        : [
            ["Inner", "Middle"],
            ["Middle", "Outer"],
          ]) {
        await user.keyboard("{Escape}");
        expect(screen.queryByRole("dialog", { name: closing })).toBeNull();
        expect(screen.getByRole("button", { name: `First control of ${next}` })).toHaveFocus();
      }
    } finally {
      view.unmount();
    }
  });
}

for (const staysMounted of [false, true]) {
  test(`a replacement dialog with an autofocused list never returns focus behind it (${staysMounted ? "mounted" : "removed"} sheet)`, async () => {
    const user = userEvent.setup();
    const view = render(
      <KeymapProvider>
        <SheetThatOpensAnother staysMounted={staysMounted} withList />
      </KeymapProvider>
    );
    const focused: Element[] = [];
    const recordFocus = (event: FocusEvent) => {
      if (event.target instanceof Element) focused.push(event.target);
    };
    try {
      await user.click(screen.getByRole("button", { name: "Menu" }));
      document.addEventListener("focusin", recordFocus);
      await user.click(screen.getByRole("button", { name: "Search" }));
      const search = screen.getByRole("dialog", { name: "Search" });
      const list = screen.getByRole("dialog", { name: "Status" });
      expect(
        focused.filter((element) => !search.contains(element) && !list.contains(element))
      ).toEqual([]);
      const box = screen.getByRole("textbox", { name: "Status words" });
      expect(search.contains(box)).toBe(false);
      expect(box).toHaveFocus();
      await user.keyboard("draft");
      expect(box).toHaveValue("draft");
      await user.keyboard("{Escape}");
      expect(screen.queryByRole("dialog", { name: "Status" })).toBeNull();
      expect(screen.getByRole("button", { name: "Status" })).toHaveFocus();
      await user.keyboard("{Escape}");
      expect(screen.getByRole("button", { name: "Menu" })).toHaveFocus();
    } finally {
      document.removeEventListener("focusin", recordFocus);
      view.unmount();
    }
  });
}

for (const immediate of [false, true]) {
  test(`a later child with an autofocused list preserves the outer dialog and its return place (${immediate ? "immediate" : "settled"})`, async () => {
    const user = userEvent.setup();
    const view = render(
      <KeymapProvider>
        <ChildDialog label="Sheet" opener="Open the sheet">
          <ChildDialog label="Inner" opener="Open the inner">
            <AutofocusedStatusList />
          </ChildDialog>
        </ChildDialog>
      </KeymapProvider>
    );
    try {
      await user.click(screen.getByRole("button", { name: "Open the sheet" }));
      if (!immediate)
        await waitFor(() =>
          expect(screen.getByRole("button", { name: "First control of Sheet" })).toHaveFocus()
        );
      await user.click(screen.getByRole("button", { name: "Open the inner" }));
      expect(screen.getByRole("textbox", { name: "Status words" })).toHaveFocus();
      await user.keyboard("{Escape}{Escape}");
      expect(screen.queryByRole("dialog", { name: "Inner" })).toBeNull();
      expect(screen.getByRole("dialog", { name: "Sheet" })).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Open the inner" })).toHaveFocus();
      await user.keyboard("{Escape}");
      expect(screen.getByRole("button", { name: "Open the sheet" })).toHaveFocus();
    } finally {
      view.unmount();
    }
  });
}

test("an explicit outer tabindex survives nested dialog and list closure", async () => {
  const user = userEvent.setup();
  const view = render(
    <KeymapProvider>
      <NestedPair outerTabIndex={0}>
        <AutofocusedStatusList />
      </NestedPair>
    </KeymapProvider>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Opener" }));
    expect(screen.getByRole("textbox", { name: "Status words" })).toHaveFocus();
    await user.keyboard("{Escape}{Escape}");
    expect(screen.getByRole("dialog", { name: "Outer" })).toHaveAttribute("tabindex", "0");
    expect(screen.getByRole("button", { name: "First control of Outer" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

for (const target of ["saved", "veto", "override"] as const) {
  test(`a replacement nested dialog inherits a public ${target} return target`, async () => {
    const user = userEvent.setup();
    const override = document.body.appendChild(document.createElement("button"));
    override.textContent = "Override";
    let reads = 0;
    const view = render(
      <KeymapProvider>
        <SheetThatOpensAnother
          staysMounted={false}
          withInner
          restoreFocusTo={() => {
            reads += 1;
            return target === "saved" ? undefined : target === "veto" ? false : override;
          }}
        />
      </KeymapProvider>
    );
    try {
      await user.click(screen.getByRole("button", { name: "Menu" }));
      expect(reads).toBe(0);
      await user.click(screen.getByRole("button", { name: "Search" }));
      expect(screen.getByRole("dialog", { name: "Inner" }).contains(document.activeElement)).toBe(
        true
      );
      await user.keyboard("{Escape}");
      expect(screen.getByRole("button", { name: "First control of Search" })).toHaveFocus();
      await user.keyboard("{Escape}");
      expect(reads).toBe(1);
      expect(document.activeElement).toBe(
        target === "saved"
          ? screen.getByRole("button", { name: "Menu" })
          : target === "veto"
            ? document.body
            : override
      );
    } finally {
      view.unmount();
      override.remove();
    }
  });
}

function PanelThatOpensThePalette() {
  const [filters, setFilters] = useState(false);
  const [searching, setSearching] = useState(false);
  return (
    <>
      <PanelTrigger label="Filters" open={filters} onOpenChange={setFilters}>
        {() => (
          <button type="button" onClick={() => setSearching(true)}>
            Search
          </button>
        )}
      </PanelTrigger>
      <Sheet label="Palette" open={searching} onClose={() => setSearching(false)} />
    </>
  );
}

test("under StrictMode an unrelated modal closes the panel on each opening", async () => {
  const user = userEvent.setup();
  const view = render(
    <StrictMode>
      <KeymapProvider>
        <PanelThatOpensThePalette />
      </KeymapProvider>
    </StrictMode>
  );
  try {
    for (const round of [1, 2]) {
      await user.click(screen.getByRole("button", { name: "Filters" }));
      await user.click(screen.getByRole("button", { name: "Search" }));
      expect(screen.getByRole("dialog", { name: "Palette" })).toBeInTheDocument();
      expect(screen.queryByRole("dialog", { name: "Filters" }), `opening ${round}`).toBeNull();
      await user.keyboard("{Escape}");
      expect(screen.queryByRole("dialog", { name: "Palette" })).toBeNull();
    }
  } finally {
    view.unmount();
  }
});

/** Whether the page's scroll is locked: the overflow of the element that scrolls the viewport,
 *  which Base UI's scroll lock writes as `overflow-y`/`overflow-x` a task after a modal opens. */
function pageScrollLocked(): boolean {
  return [document.documentElement, document.body].some((element) =>
    /hidden|clip/.test(getComputedStyle(element).overflowY)
  );
}

/** The inline styles a scroll lock writes and its release must put back exactly. */
function pageInlineStyles(): readonly string[] {
  return [document.documentElement.style.cssText, document.body.style.cssText];
}

test("nested modals isolate the page and keep scroll locked until the last modal closes", async () => {
  const user = userEvent.setup();
  // An earlier test's released lock comes off a task after it unmounts.
  await waitFor(() => expect(pageScrollLocked()).toBe(false));
  const before = pageInlineStyles();
  const view = render(
    <KeymapProvider>
      <button type="button">Behind</button>
      <NestedPair />
    </KeymapProvider>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Opener" }));
    expect(screen.queryByRole("button", { name: "Behind" })).toBeNull();
    expect(screen.getByRole("button", { name: "First control of Inner" })).toBeInTheDocument();
    await waitFor(() => expect(pageScrollLocked()).toBe(true));
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("button", { name: "Behind" })).toBeNull();
    // A released lock comes off a task later, so the outer modal's lock is read after that task.
    await act(() => new Promise((resolve) => setTimeout(resolve, 20)));
    expect(pageScrollLocked()).toBe(true);
    await user.keyboard("{Escape}");
    expect(screen.getByRole("button", { name: "Behind" })).toBeInTheDocument();
    await waitFor(() => expect(pageInlineStyles()).toEqual(before));
    expect(pageScrollLocked()).toBe(false);
  } finally {
    view.unmount();
  }
});

function RouteSheet() {
  const [open, setOpen] = useState(true);
  const navigate = useNavigate();
  const location = useLocation();
  useCloseOnNavigation(open, () => setOpen(false));
  return (
    <>
      <output data-testid="address">
        {location.pathname}
        {location.search}
        {location.hash}
      </output>
      <Sheet label="Route sheet" open={open} onClose={() => setOpen(false)}>
        <button type="button" onClick={() => navigate("/next?q=1#part")}>
          Push
        </button>
        <button type="button" onClick={() => navigate(-1)}>
          Back
        </button>
        <button type="button" onClick={() => navigate("/corrected", { replace: true })}>
          Correct
        </button>
        <button type="button" onClick={() => navigate("/start", { replace: true })}>
          Same address
        </button>
      </Sheet>
    </>
  );
}

for (const [action, address, closes] of [
  ["Push", "/next?q=1#part", true],
  ["Back", "/before", true],
  ["Correct", "/corrected", false],
  ["Same address", "/start", true],
] as const) {
  test(`route ${action} ${closes ? "closes" : "preserves"} a mounted modal without closing on mount`, async () => {
    const user = userEvent.setup();
    const view = render(
      <MemoryRouter initialEntries={["/before", "/start"]} initialIndex={1}>
        <KeymapProvider>
          <RouteSheet />
        </KeymapProvider>
      </MemoryRouter>
    );
    try {
      expect(screen.getByRole("dialog", { name: "Route sheet" })).toBeInTheDocument();
      await user.click(screen.getByRole("button", { name: action }));
      expect(screen.getByTestId("address")).toHaveTextContent(address);
      expect(screen.queryByRole("dialog", { name: "Route sheet" }) === null).toBe(closes);
    } finally {
      view.unmount();
    }
  });
}

test("media-query ownership follows the query and removes the old change listener", () => {
  const listeners = new Map<string, Set<() => void>>();
  const matches = new Map([
    ["(max-width: 48rem)", true],
    ["(max-width: 80rem)", false],
  ]);
  const media = spyOn(window, "matchMedia").mockImplementation((query) => {
    const heard = listeners.get(query) ?? new Set<() => void>();
    listeners.set(query, heard);
    return {
      media: query,
      get matches() {
        return matches.get(query) ?? false;
      },
      onchange: null,
      addEventListener: (_: string, listener: () => void) => heard.add(listener),
      removeEventListener: (_: string, listener: () => void) => heard.delete(listener),
      addListener: () => {},
      removeListener: () => {},
      dispatchEvent: () => true,
    } as unknown as MediaQueryList;
  });
  function Query({ query }: { query: string }) {
    return <output>{useMediaQuery(query) ? "phone" : "desktop"}</output>;
  }
  const view = render(<Query query="(max-width: 48rem)" />);
  try {
    expect(view.getByText("phone")).toBeInTheDocument();
    act(() => {
      matches.set("(max-width: 48rem)", false);
      for (const listener of listeners.get("(max-width: 48rem)") ?? []) listener();
    });
    expect(view.getByText("desktop")).toBeInTheDocument();
    view.rerender(<Query query="(max-width: 80rem)" />);
    expect(listeners.get("(max-width: 48rem)")?.size).toBe(0);
    act(() => {
      matches.set("(max-width: 80rem)", true);
      for (const listener of listeners.get("(max-width: 80rem)") ?? []) listener();
    });
    expect(view.getByText("phone")).toBeInTheDocument();
  } finally {
    view.unmount();
    media.mockRestore();
  }
  expect(listeners.get("(max-width: 80rem)")?.size).toBe(0);
});

test("a kept-mounted thread closed while focus is in its portalled list returns to its opener", async () => {
  const user = userEvent.setup();
  const closeThread = { current: () => {} };
  function Thread() {
    const [open, setOpen] = useState(false);
    const [list, setList] = useState(false);
    closeThread.current = () => setOpen(false);
    return (
      <Sheet label="Sheet" open onClose={() => {}}>
        <button type="button" onClick={() => setOpen(true)}>
          Open the thread
        </button>
        <Dialog open={open} onOpenChange={setOpen}>
          <DialogPopup aria-label="Thread" keepMounted>
            <PanelTrigger label="Status" open={list} onOpenChange={setList}>
              {() => <button type="button">Todo</button>}
            </PanelTrigger>
          </DialogPopup>
        </Dialog>
      </Sheet>
    );
  }
  const view = render(
    <KeymapProvider>
      <Thread />
    </KeymapProvider>
  );
  try {
    const opener = screen.getByRole("button", { name: "Open the thread" });
    await user.click(opener);
    const thread = screen.getByRole("dialog", { name: "Thread" });
    await user.click(screen.getByRole("button", { name: "Status" }));
    const list = screen.getByRole("dialog", { name: "Status" });
    expect(thread.contains(list)).toBe(false);
    expect(list.contains(document.activeElement)).toBe(true);
    act(() => closeThread.current());
    // A kept-mounted popup finishes its exit after the close commits.
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Thread" })).toBeNull());
    expect(screen.getByRole("dialog", { name: "Sheet" })).toBeInTheDocument();
    expect(opener).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a hidden parent's public false veto gives its surviving child no return target", async () => {
  const user = userEvent.setup();
  function Page() {
    const [parent, setParent] = useState(false);
    const [child, setChild] = useState(false);
    return (
      <>
        <button
          type="button"
          onClick={() => {
            setParent(true);
            setChild(true);
          }}
        >
          Persistent opener
        </button>
        <Dialog open={parent} onOpenChange={setParent} restoreFocusTo={() => false}>
          <DialogPopup aria-label="Parent" keepMounted>
            <button type="button">Parent field</button>
            <Dialog open={child} onOpenChange={setChild}>
              <DialogPopup aria-label="Surviving child">
                <button type="button" onClick={() => setParent(false)}>
                  Hide parent
                </button>
                <input aria-label="Child draft" />
              </DialogPopup>
            </Dialog>
          </DialogPopup>
        </Dialog>
      </>
    );
  }
  const view = render(
    <KeymapProvider>
      <Page />
    </KeymapProvider>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Persistent opener" }));
    await user.click(screen.getByRole("button", { name: "Hide parent" }));
    const child = screen.getByRole("dialog", { name: "Surviving child" });
    expect(child.contains(document.activeElement)).toBe(true);
    expect(screen.queryByRole("dialog", { name: "Parent" })).toBeNull();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog", { name: "Surviving child" })).toBeNull();
    expect(document.activeElement).toBe(document.body);
  } finally {
    view.unmount();
  }
});

test("a modal's explicit false return veto does not fall through to its connected opener", async () => {
  const user = userEvent.setup();
  function Page() {
    const [open, setOpen] = useState(false);
    return (
      <>
        <button type="button" onClick={() => setOpen(true)}>
          Open vetoed dialog
        </button>
        <Sheet
          label="Vetoed"
          open={open}
          onClose={() => setOpen(false)}
          restoreFocusTo={() => false}
        />
      </>
    );
  }
  const view = render(
    <KeymapProvider>
      <Page />
    </KeymapProvider>
  );
  try {
    await user.click(screen.getByRole("button", { name: "Open vetoed dialog" }));
    expect(screen.getByRole("button", { name: "First control of Vetoed" })).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.activeElement).toBe(document.body);
  } finally {
    view.unmount();
  }
});

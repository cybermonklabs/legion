import { expect, test } from "bun:test";
import { Dialog, DialogPopup, holdModal } from "@legion/design/ui";
import { fireEvent, render, screen } from "@testing-library/react";
import { type CSSProperties, type ReactNode, useRef } from "react";

import { nextFrame } from "../../__tests__/frames";
import { installResizeObserver } from "../../__tests__/scroll-box";
import {
  CLEARANCE_PROPERTY,
  DIALOG_FOOT_ATTRIBUTE,
  DIALOG_FOOT_PROPERTY,
  DOCUMENT_SCROLL_ATTRIBUTE,
  type FootLayer,
  MARK_ATTRIBUTE,
  OVER_STATUS_ATTRIBUTE,
  useFootInset,
} from "../../hooks/useFootInset";

const INSET = "--foot-layer-inset";

const FLOAT_HEIGHT = 40;

function FootBox({
  gap,
  height,
  style,
}: {
  gap: number;
  height: number;
  style: CSSProperties;
}): ReactNode {
  const box = useRef<HTMLElement | null>(null);
  useFootInset(box, true, "page");
  return (
    <section
      ref={(node) => {
        box.current = node;
        if (node === null) return;
        node.getBoundingClientRect = () =>
          new DOMRect(0, window.innerHeight - gap - height, 400, height);
      }}
      data-testid="page-foot"
      style={style}
    />
  );
}

function Float({ layer = "banner" }: { layer?: FootLayer }): ReactNode {
  const float = useRef<HTMLElement | null>(null);
  useFootInset(float, true, layer);
  return (
    <div
      ref={(node) => {
        float.current = node;
        if (node === null) return;
        node.getBoundingClientRect = () =>
          new DOMRect(600, window.innerHeight - FLOAT_HEIGHT, 300, FLOAT_HEIGHT);
      }}
      data-testid="float"
      style={{ position: "fixed" }}
    />
  );
}

function bannerInset(): string {
  return screen.getByTestId("float").style.getPropertyValue(INSET);
}

const HELD: CSSProperties = { bottom: 0, position: "sticky", top: "auto" };

test("a box held at the screen's foot lifts the float above it, and one scrolled away with room under it lifts nothing", () => {
  const held = render(
    <>
      <FootBox gap={0} height={58} style={HELD} />
      <Float />
    </>
  );
  const heldFloat = screen.getByTestId("float");
  expect(bannerInset()).toBe("58px");
  held.unmount();
  expect(heldFloat.style.getPropertyValue(INSET)).toBe("");

  const nearlyHeld = render(
    <>
      <FootBox gap={0.5} height={58} style={HELD} />
      <Float />
    </>
  );
  const nearlyHeldFloat = screen.getByTestId("float");
  expect(bannerInset()).toBe("58.5px");
  nearlyHeld.unmount();
  expect(nearlyHeldFloat.style.getPropertyValue(INSET)).toBe("");

  const scrolledAway = render(
    <>
      <FootBox gap={120} height={58} style={HELD} />
      <Float />
    </>
  );
  expect(bannerInset()).toBe("");
  scrolledAway.unmount();
});

test("a box held at the page's foot lifts no float over an open dialog, and lifts it again once the dialog closes", () => {
  const view = render(
    <>
      <FootBox gap={0} height={186} style={HELD} />
      <div data-testid="dialog" />
      <Float />
    </>
  );
  try {
    expect(bannerInset()).toBe("186px");
    const close = holdModal(screen.getByTestId("dialog"));
    expect(bannerInset()).toBe("");
    close();
    expect(bannerInset()).toBe("186px");
  } finally {
    view.unmount();
  }
});

test("a box held at the foot of the open dialog lifts the float above it", () => {
  const view = render(
    <>
      <FootBox gap={0} height={186} style={HELD} />
      <div data-testid="dialog">
        <FootBox gap={0} height={58} style={HELD} />
      </div>
      <Float />
    </>
  );
  const close = holdModal(screen.getByTestId("dialog"));
  try {
    expect(bannerInset()).toBe("58px");
  } finally {
    close();
    view.unmount();
  }
});

test("an open dialog under a float is told the height that the float takes at the foot, and one beside it is not", () => {
  const view = render(
    <>
      <div data-testid="dialog" />
      <Float />
    </>
  );
  const dialogFoot = () => document.documentElement.style.getPropertyValue(DIALOG_FOOT_PROPERTY);
  const dialog = screen.getByTestId("dialog");
  try {
    expect(dialogFoot()).toBe("");
    for (const [left, told] of [
      [500, `${FLOAT_HEIGHT + 2 * 16}px`],
      [100, ""],
    ] as const) {
      dialog.getBoundingClientRect = () => new DOMRect(left, 80, 400, window.innerHeight - 96);
      const close = holdModal(dialog);
      expect(dialogFoot()).toBe(told);
      expect(document.documentElement.hasAttribute(DIALOG_FOOT_ATTRIBUTE)).toBe(told !== "");
      close();
      expect(dialogFoot()).toBe("");
      expect(document.documentElement.hasAttribute(DIALOG_FOOT_ATTRIBUTE)).toBe(false);
    }
  } finally {
    view.unmount();
  }
});

test("a dialog of the shared frame is told the height of the update notice and not of Pending changes, which stands behind it", () => {
  const withFloats = (floats: ReactNode) => (
    <>
      <Dialog open>
        <DialogPopup aria-label="Invite" />
      </Dialog>
      {floats}
    </>
  );
  const view = render(withFloats(<Float layer="status" />));
  const dialogFoot = () => document.documentElement.style.getPropertyValue(DIALOG_FOOT_PROPERTY);
  try {
    screen.getByRole("dialog").getBoundingClientRect = () =>
      new DOMRect(500, 80, 400, window.innerHeight - 96);
    fireEvent(window, new Event("resize"));
    expect(dialogFoot()).toBe("");
    view.rerender(
      withFloats(
        <>
          <Float layer="status" />
          <Float />
        </>
      )
    );
    expect(dialogFoot()).toBe(`${FLOAT_HEIGHT + 2 * 16}px`);
  } finally {
    view.unmount();
  }
});

test("a dialog marked as standing in front of Pending changes is told the height of the update notice alone", () => {
  const view = render(
    <>
      <div data-testid="dialog" {...{ [OVER_STATUS_ATTRIBUTE]: "" }} />
      <Float />
      <Float layer="status" />
    </>
  );
  const dialog = screen.getByTestId("dialog");
  dialog.getBoundingClientRect = () => new DOMRect(500, 80, 400, window.innerHeight - 96);
  const close = holdModal(dialog);
  try {
    expect(document.documentElement.style.getPropertyValue(DIALOG_FOOT_PROPERTY)).toBe(
      `${FLOAT_HEIGHT + 2 * 16}px`
    );
  } finally {
    close();
    view.unmount();
  }
});

test("an open dialog is told nothing of a button that the page floats behind it", () => {
  const view = render(
    <>
      <div data-testid="dialog" />
      <Float layer="top" />
    </>
  );
  const dialog = screen.getByTestId("dialog");
  dialog.getBoundingClientRect = () => new DOMRect(500, 80, 400, window.innerHeight - 96);
  const close = holdModal(dialog);
  try {
    expect(document.documentElement.style.getPropertyValue(DIALOG_FOOT_PROPERTY)).toBe("");
  } finally {
    close();
    view.unmount();
  }
});

test("a growing foot box moves the banner without changing the document's style", () => {
  const sizes = installResizeObserver();
  const view = render(
    <>
      <FootBox gap={0} height={58} style={HELD} />
      <Float />
    </>
  );
  try {
    const root = document.documentElement;
    const before = root.style.cssText;
    const foot = screen.getByTestId("page-foot");
    foot.getBoundingClientRect = () => new DOMRect(0, window.innerHeight - 82, 400, 82);
    sizes.resize(foot);
    expect(root.style.cssText).toBe(before);
    expect(bannerInset()).toBe("82px");
  } finally {
    view.unmount();
    sizes.restore();
  }
});

test("a box sticky to the top lifts nothing, even where its bottom edge meets the screen's", () => {
  const docked = render(
    <>
      <FootBox gap={0} height={58} style={{ bottom: "4rem", position: "sticky", top: 0 }} />
      <Float />
    </>
  );
  expect(bannerInset()).toBe("");
  docked.unmount();
});

function FrameColumn({ box, order }: { box: boolean; order: number }): ReactNode {
  return (
    <div
      data-testid="column"
      style={{ display: "flex", flexDirection: "column" }}
      {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }}
    >
      <p data-testid="row">The outline's last row.</p>
      {box ? <FootBox gap={0} height={56} style={{ ...HELD, order }} /> : null}
    </div>
  );
}

test("the frame's column takes the room above a box sticky to its foot that its spacer lands above, and none above one it would land under", async () => {
  Object.defineProperty(document, "elementsFromPoint", {
    configurable: true,
    value: () => [screen.getByTestId("float"), screen.getByTestId("row")],
  });
  const column = () => screen.getByTestId("column");
  try {
    const view = render(
      <>
        <FrameColumn box={false} order={1} />
        <Float />
      </>
    );
    await nextFrame();
    expect(column()).toHaveAttribute(MARK_ATTRIBUTE, "padding");
    expect(column().style.paddingBottom).toBe("72px");
    view.rerender(
      <>
        <FrameColumn box order={1} />
        <Float />
      </>
    );
    await nextFrame();
    expect(column()).toHaveAttribute(MARK_ATTRIBUTE, "after");
    expect(column().style.getPropertyValue(CLEARANCE_PROPERTY)).toBe("72px");
    expect(column().style.paddingBottom).toBe("");
    view.unmount();

    const under = render(
      <>
        <FrameColumn box order={0} />
        <Float />
      </>
    );
    await nextFrame();
    expect(column()).not.toHaveAttribute(MARK_ATTRIBUTE);
    under.unmount();
  } finally {
    Reflect.deleteProperty(document, "elementsFromPoint");
  }
});

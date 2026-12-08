import { expect, test } from "bun:test";
import { act, cleanup, render } from "@testing-library/react";
import { createRef, useLayoutEffect } from "react";

import { framesByHand } from "../issue-page/outline-fixtures";
import { QuoteRecoveryPlace } from "./quote-recovery-place";

/** A turn list drawn first with Retry, then with a field whose layout reads the list's anchoring. */
function quoteList({ quiet = true, value = "auto", priority = "important", count = 1 } = {}) {
  const region = document.createElement("div");
  region.style.setProperty("overflow-anchor", value, priority);
  document.body.append(region);
  const seen: string[] = [];
  const boundaries = ["first", "second"].slice(0, count).map((name) => ({
    name,
    ref: createRef<QuoteRecoveryPlace>(),
  }));
  function Field() {
    useLayoutEffect(() => {
      seen.push(region.style.getPropertyValue("overflow-anchor"));
    });
    return <textarea aria-label="Reply" defaultValue={"> Quoted words.\n\n"} />;
  }
  const drawn = (pending: boolean) => (
    <>
      {boundaries.map(({ name, ref }) => (
        <QuoteRecoveryPlace
          key={name}
          pending={pending}
          quiet={() => quiet}
          ref={ref}
          region={region}
        >
          {pending ? <Field /> : <button type="button">Retry</button>}
        </QuoteRecoveryPlace>
      ))}
    </>
  );
  const view = render(drawn(false), { container: region });
  return {
    boundaries,
    recover: () => view.rerender(drawn(true)),
    region,
    seen,
    view,
  };
}

test("a quiet quote recovery blocks native anchoring before layout through quote intake", async () => {
  const frames = framesByHand();
  const list = quoteList();
  const rootStyle = document.documentElement.style.cssText;
  const bodyStyle = document.body.style.cssText;
  try {
    list.recover();
    expect(
      list.seen,
      "a quiet quote recovery must suppress native anchoring before layout"
    ).toEqual(["none"]);
    // A delayed quote intake must not outlast a hold counted from the first recovery commit.
    await frames.run();
    await frames.run();
    expect(list.region.style.getPropertyValue("overflow-anchor")).toBe("none");
    act(() => list.boundaries[0]?.ref.current?.quoteTaken());
    await frames.run();
    expect(list.region.style.getPropertyValue("overflow-anchor")).toBe("none");
    await frames.run();
    expect(list.region.style.getPropertyValue("overflow-anchor")).toBe("auto");
    expect(list.region.style.getPropertyPriority("overflow-anchor")).toBe("important");
    expect(document.documentElement.style.cssText, "the quote hold must stay off the root").toBe(
      rootStyle
    );
    expect(document.body.style.cssText, "the quote hold must stay off the body").toBe(bodyStyle);
  } finally {
    act(cleanup);
    list.region.remove();
    frames.restore();
  }
});

test("a live reader quote keeps the list's own native anchoring", () => {
  const list = quoteList({ quiet: false });
  try {
    list.recover();
    expect(list.seen, "a live quote must keep its own anchoring and placement").toEqual(["auto"]);
    act(() => list.boundaries[0]?.ref.current?.quoteTaken());
    expect(list.region.style.getPropertyValue("overflow-anchor")).toBe("auto");
    expect(list.region.style.getPropertyPriority("overflow-anchor")).toBe("important");
  } finally {
    act(cleanup);
    list.region.remove();
  }
});

test("a quiet quote recovery restores an absent inline anchoring value", async () => {
  const frames = framesByHand();
  const list = quoteList({ priority: "", value: "" });
  try {
    list.recover();
    expect(list.seen).toEqual(["none"]);
    act(() => list.boundaries[0]?.ref.current?.quoteTaken());
    await frames.run();
    await frames.run();
    expect(list.region.style.getPropertyValue("overflow-anchor")).toBe("");
    expect(list.region.style.getPropertyPriority("overflow-anchor")).toBe("");
  } finally {
    act(cleanup);
    list.region.remove();
    frames.restore();
  }
});

test("two quiet quote recoveries restore their shared list only after both intakes", async () => {
  const frames = framesByHand();
  const list = quoteList({ count: 2 });
  try {
    list.recover();
    expect(list.seen).toEqual(["none", "none"]);
    act(() => list.boundaries[0]?.ref.current?.quoteTaken());
    await frames.run();
    await frames.run();
    expect(list.region.style.getPropertyValue("overflow-anchor")).toBe("none");
    act(() => list.boundaries[1]?.ref.current?.quoteTaken());
    await frames.run();
    await frames.run();
    expect(list.region.style.getPropertyValue("overflow-anchor")).toBe("auto");
    expect(list.region.style.getPropertyPriority("overflow-anchor")).toBe("important");
  } finally {
    act(cleanup);
    list.region.remove();
    frames.restore();
  }
});

test("unmount ends a quiet quote's hold and cancels its pending release frame", async () => {
  const frames = framesByHand();
  const list = quoteList();
  try {
    list.recover();
    act(() => list.boundaries[0]?.ref.current?.quoteTaken());
    await frames.run();
    list.view.unmount();
    expect(list.region.style.getPropertyValue("overflow-anchor")).toBe("auto");
    expect(list.region.style.getPropertyPriority("overflow-anchor")).toBe("important");
    expect(frames.asked()).toEqual([]);
  } finally {
    act(cleanup);
    list.region.remove();
    frames.restore();
  }
});

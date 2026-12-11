import { expect, spyOn, test } from "bun:test";
import { AnchoringHold } from "@legion/design/shell/native-anchoring";
import { act } from "@testing-library/react";

/** Holds frames until the row runs them, as the dialog tests' held-frame fixture does. */
function framesByHand() {
  const asked = new Map<number, FrameRequestCallback>();
  let last = 0;
  const request = spyOn(window, "requestAnimationFrame").mockImplementation((callback) => {
    last += 1;
    asked.set(last, callback);
    return last;
  });
  const cancel = spyOn(window, "cancelAnimationFrame").mockImplementation((frame) => {
    asked.delete(frame);
  });
  return {
    asked: () => [...asked.keys()],
    restore: () => {
      request.mockRestore();
      cancel.mockRestore();
    },
    run: (frames = [...asked.keys()]) =>
      act(async () => {
        for (const frame of frames) {
          const callback = asked.get(frame);
          asked.delete(frame);
          callback?.(performance.now());
        }
      }),
  };
}

for (const firstReleased of ["first", "second"] as const) {
  for (const value of ["auto", ""] as const) {
    test(`overlapping holds restore ${value || "an absent value"} only after both owners release, ${firstReleased} owner first`, async () => {
      const frames = framesByHand();
      const box = document.createElement("div");
      const priority = value === "" ? "" : "important";
      if (value !== "") box.style.setProperty("overflow-anchor", value, priority);
      document.body.append(box);
      const first = new AnchoringHold();
      const second = new AnchoringHold();
      const earlier = firstReleased === "first" ? first : second;
      const later = firstReleased === "first" ? second : first;
      try {
        first.hold(box);
        second.hold(box);
        earlier.release();
        expect(box.style.getPropertyValue("overflow-anchor")).toBe("none");
        expect(box.style.getPropertyPriority("overflow-anchor")).toBe("");
        // Releasing an owner twice must not end the other owner's hold.
        earlier.release();
        expect(box.style.getPropertyValue("overflow-anchor")).toBe("none");
        later.releaseAfterRendering();
        await frames.run();
        expect(box.style.getPropertyValue("overflow-anchor")).toBe("none");
        await frames.run();
        expect(box.style.getPropertyValue("overflow-anchor")).toBe(value);
        expect(box.style.getPropertyPriority("overflow-anchor")).toBe(priority);
        if (value === "") expect(box.style.length).toBe(0);
      } finally {
        first.release();
        second.release();
        box.remove();
        frames.restore();
      }
    });
  }
}

for (const framesBeforeRenewal of [0, 1]) {
  test(`a renewed hold after ${framesBeforeRenewal} release frames cancels its release without adding an owner`, async () => {
    const frames = framesByHand();
    const box = document.createElement("div");
    box.style.setProperty("overflow-anchor", "auto", "important");
    document.body.append(box);
    const first = new AnchoringHold();
    const second = new AnchoringHold();
    try {
      first.hold(box);
      second.hold(box);
      first.releaseAfterRendering();
      for (let frame = 0; frame < framesBeforeRenewal; frame += 1) await frames.run();
      first.hold(box);
      expect(frames.asked()).toEqual([]);
      await frames.run();
      await frames.run();
      second.release();
      expect(box.style.getPropertyValue("overflow-anchor")).toBe("none");
      first.release();
      expect(box.style.getPropertyValue("overflow-anchor")).toBe("auto");
      expect(box.style.getPropertyPriority("overflow-anchor")).toBe("important");
    } finally {
      first.release();
      second.release();
      box.remove();
      frames.restore();
    }
  });
}

test("changing boxes releases the old box only after its remaining owner releases", () => {
  const oldBox = document.createElement("div");
  const nextBox = document.createElement("div");
  oldBox.style.setProperty("overflow-anchor", "auto", "important");
  document.body.append(oldBox, nextBox);
  const first = new AnchoringHold();
  const second = new AnchoringHold();
  try {
    first.hold(oldBox);
    second.hold(oldBox);
    first.hold(nextBox);
    expect(oldBox.style.getPropertyValue("overflow-anchor")).toBe("none");
    expect(nextBox.style.getPropertyValue("overflow-anchor")).toBe("none");
    first.release();
    expect(nextBox.style.getPropertyValue("overflow-anchor")).toBe("");
    expect(oldBox.style.getPropertyValue("overflow-anchor")).toBe("none");
    second.release();
    expect(oldBox.style.getPropertyValue("overflow-anchor")).toBe("auto");
    expect(oldBox.style.getPropertyPriority("overflow-anchor")).toBe("important");
  } finally {
    first.release();
    second.release();
    oldBox.remove();
    nextBox.remove();
  }
});

test("a repeated two-frame release replaces the pending release and an immediate release cancels it", async () => {
  const frames = framesByHand();
  const box = document.createElement("div");
  document.body.append(box);
  const anchoring = new AnchoringHold();
  try {
    anchoring.hold(box);
    anchoring.releaseAfterRendering();
    await frames.run();
    anchoring.releaseAfterRendering();
    await frames.run();
    expect(box.style.getPropertyValue("overflow-anchor")).toBe("none");
    await frames.run();
    expect(box.style.getPropertyValue("overflow-anchor")).toBe("");
    anchoring.hold(box);
    anchoring.releaseAfterRendering();
    await frames.run();
    anchoring.release();
    expect(box.style.getPropertyValue("overflow-anchor")).toBe("");
    expect(frames.asked()).toEqual([]);
  } finally {
    anchoring.release();
    box.remove();
    frames.restore();
  }
});

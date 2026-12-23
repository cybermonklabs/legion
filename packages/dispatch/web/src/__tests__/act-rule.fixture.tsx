import { afterAll, expect, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import { act, render, screen, waitFor } from "@testing-library/react";
import { act as reactAct, useEffect, useState } from "react";
import { createRoot } from "react-dom/client";

import { quietConsoleError } from "./act-warnings";
import { type HeldCount, heldCount, useHeldCount } from "./held-count";

function CountSetInsideAct({ held }: { held: HeldCount }) {
  return <p>{useHeldCount(held)}</p>;
}

function CountSetOutsideAct({ held }: { held: HeldCount }) {
  return <p>{useHeldCount(held)}</p>;
}

function CountSetInWaitFor({ held }: { held: HeldCount }) {
  return <p>{useHeldCount(held)}</p>;
}

function CountSetWhileQuiet({ held }: { held: HeldCount }) {
  return <p>{useHeldCount(held)}</p>;
}

test("a state set inside act passes", () => {
  const held = heldCount();
  render(<CountSetInsideAct held={held} />);
  act(() => {
    held.set(1);
  });
  expect(screen.getByText("count 1")).toBeInTheDocument();
});

test("a state set outside act fails its row", () => {
  const held = heldCount();
  render(<CountSetOutsideAct held={held} />);
  held.set(1);
});

test("a state set outside act fails its row while console.error is quiet", () => {
  const held = heldCount();
  render(<CountSetWhileQuiet held={held} />);
  const logged = quietConsoleError();
  try {
    held.set(1);
  } finally {
    logged.mockRestore();
  }
});

test("an act inside a waitFor callback fails its row", async () => {
  const held = heldCount();
  render(<CountSetInWaitFor held={held} />);
  await waitFor(() => {
    void reactAct(() => {
      held.set(1);
    });
  });
});

function LateTimerCount() {
  const [landed, setLanded] = useState(false);
  useEffect(() => {
    const timer = setTimeout(() => setLanded(true), 20);
    return () => clearTimeout(timer);
  }, []);
  return <p>{landed ? "landed" : "waiting"}</p>;
}

afterAll(async () => {
  const container = document.body.appendChild(document.createElement("div"));
  const root = createRoot(container);
  act(() => {
    root.render(<LateTimerCount />);
  });
  await until(
    "LateTimerCount's timer to land its update",
    () => container.textContent === "landed"
  );
  act(() => {
    root.unmount();
  });
  container.remove();
});

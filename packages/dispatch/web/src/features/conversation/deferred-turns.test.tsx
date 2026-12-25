import { afterAll, beforeAll, expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState, useSyncExternalStore } from "react";

import { type DeferredTurns, useDeferredTurns } from "./deferred-turns";

class SilentIntersectionObserver {
  observe(): void {}
  unobserve(): void {}
  disconnect(): void {}
}

const realObserver = Reflect.get(globalThis, "IntersectionObserver");
const realBox = HTMLElement.prototype.getBoundingClientRect;

beforeAll(() => {
  Reflect.set(globalThis, "IntersectionObserver", SilentIntersectionObserver);
  HTMLElement.prototype.getBoundingClientRect = () => new DOMRect(0, 0, 400, 100);
});

afterAll(() => {
  Reflect.set(globalThis, "IntersectionObserver", realObserver);
  HTMLElement.prototype.getBoundingClientRect = realBox;
});

function Turn({ deferred, id }: { deferred: DeferredTurns; id: string }): ReactNode {
  const drawn = useSyncExternalStore(
    (listener) => deferred.subscribe(id, listener),
    () => deferred.drawn(id)
  );
  return drawn ? (
    <li data-turn={id}>turn {id}</li>
  ) : (
    <li data-turn={id} data-turn-deferred="">
      stand-in {id}
    </li>
  );
}

function Turns({ ids }: { ids: readonly string[] }): ReactNode {
  const [list, setList] = useState<HTMLOListElement | null>(null);
  const deferred = useDeferredTurns(list, "data-turn");
  return (
    <ol ref={setList}>
      {ids.map((id) => (
        <Turn deferred={deferred} id={id} key={id} />
      ))}
    </ol>
  );
}

test("a list that data draws shows its turns on screen at once, not their stand-ins first", () => {
  const view = render(<Turns ids={["first"]} />);
  try {
    expect(screen.getByText("turn first")).toBeInTheDocument();
    expect(screen.queryByText("stand-in first")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a turn that data adds on screen shows at once, not its stand-in first", async () => {
  const view = render(<Turns ids={[]} />);
  try {
    await act(async () => view.rerender(<Turns ids={["added"]} />));
    expect(screen.getByText("turn added")).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("right after a press, a turn on screen shows its stand-in first", async () => {
  const view = render(<Turns ids={[]} />);
  try {
    await userEvent.setup().pointer({ keys: "[MouseLeft>]", target: document.body });
    await act(async () => view.rerender(<Turns ids={["pressed"]} />));
    expect(screen.getByText("stand-in pressed")).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

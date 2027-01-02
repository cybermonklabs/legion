import { expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import {
  createRef,
  type ReactNode,
  type Ref,
  useImperativeHandle,
  useLayoutEffect,
  useState,
} from "react";

import { installIntersectionObserver } from "../__tests__/intersection-observer";
import { installResizeObserver } from "../__tests__/scroll-box";
import { FIRST_CARDS, type NearCards, useCardNear, useNearCards } from "./near-cards";

function Card({ cards, first, id }: { cards: NearCards; first: boolean; id: string }): ReactNode {
  return (
    <li data-testid={id} data-turn={id}>
      {String(useCardNear(cards, id, first))}
    </li>
  );
}

function List({ ids, root = null }: { ids: readonly string[]; root?: Element | null }): ReactNode {
  const [list, setList] = useState<HTMLElement | null>(null);
  const cards = useNearCards(list, { attribute: "data-turn", root });
  return (
    <ol ref={setList}>
      {ids.map((id, index) => (
        <Card cards={cards} first={index < FIRST_CARDS} id={id} key={id} />
      ))}
    </ol>
  );
}

function near(id: string): string | null {
  return screen.getByTestId(id).textContent;
}

const DRAWN = Array.from({ length: FIRST_CARDS + 2 }, (_, index) => `card-${index}`);

test("where the browser has no IntersectionObserver, every card counts as near", () => {
  const original = globalThis.IntersectionObserver;
  globalThis.IntersectionObserver = undefined as unknown as typeof IntersectionObserver;
  const view = render(<List ids={DRAWN} />);
  try {
    expect(DRAWN.map(near)).toEqual(DRAWN.map(() => "true"));
  } finally {
    view.unmount();
    globalThis.IntersectionObserver = original;
  }
});

function InTheCommit({ run }: { run: () => void }): null {
  useLayoutEffect(run, [run]);
  return null;
}

test("a card the screen reports near between its render and its commit counts as near", () => {
  const nearIds = new Set<string>();
  const cards: NearCards = {
    keep: (id) => nearIds.add(id),
    near: (id) => nearIds.has(id),
    released: () => false,
    show: (id) => nearIds.add(id),
    subscribe: () => () => {},
    watches: true,
  };
  const view = render(
    <>
      <InTheCommit
        run={() => {
          nearIds.add("late");
        }}
      />
      <Card cards={cards} first={false} id="late" />
    </>
  );
  try {
    expect(near("late")).toBe("true");
  } finally {
    view.unmount();
  }
});

test("a list in a scroller watches two of its heights above and below it, again as its height changes, and a list of the page's screen two screens", () => {
  const control = installIntersectionObserver();
  const resize = installResizeObserver();
  const Stub = globalThis.IntersectionObserver;
  const options: (IntersectionObserverInit | undefined)[] = [];
  globalThis.IntersectionObserver = class extends Stub {
    constructor(callback: IntersectionObserverCallback, init?: IntersectionObserverInit) {
      super(callback, init);
      options.push(init);
    }
  };
  const scroller = document.createElement("div");
  let height = 669;
  Object.defineProperty(scroller, "clientHeight", { get: () => height });
  document.body.append(scroller);
  try {
    const view = render(<List ids={DRAWN} root={scroller} />, { container: scroller });
    expect(options.at(-1)?.rootMargin).toBe("1338px 0px");
    expect(options.at(-1)?.root).toBe(scroller);
    height = 500;
    resize.resize(scroller);
    expect(options.at(-1)?.rootMargin).toBe("1000px 0px");

    view.rerender(<List ids={DRAWN} />);
    expect(options.at(-1)).toEqual({ root: null, rootMargin: "200% 0px" });
    expect(resize.live()).toBe(0);
    view.unmount();
  } finally {
    scroller.remove();
    control.restore();
    resize.restore();
  }
});

function Released({ handle }: { handle: Ref<NearCards> }): ReactNode {
  const [list, setList] = useState<HTMLElement | null>(null);
  const cards = useNearCards(list, { attribute: "data-turn", release: "400% 0px", root: null });
  useImperativeHandle(handle, () => cards, [cards]);
  return (
    <ol ref={setList}>
      <Card cards={cards} first={false} id="far" />
    </ol>
  );
}

test("show draws a card that went far again at once, where keep leaves it held until the screen reports it near", () => {
  const control = installIntersectionObserver();
  const handle = createRef<NearCards>();
  const view = render(<Released handle={handle} />);
  try {
    expect(near("far")).toBe("false");
    act(() => control.show(screen.getByTestId("far")));
    expect(near("far")).toBe("true");
    act(() => control.away(screen.getByTestId("far"), 5, document.body));
    expect(near("far")).toBe("false");
    act(() => handle.current?.keep("far"));
    expect(near("far"), "keep leaves a card that went far held").toBe("false");
    act(() => handle.current?.show("far"));
    expect(near("far")).toBe("true");
  } finally {
    view.unmount();
    control.restore();
  }
});

function Watched({ heard, tag }: { heard: string[]; tag: string }): ReactNode {
  const [list, setList] = useState<HTMLElement | null>(null);
  const cards = useNearCards(list, { attribute: "data-turn", release: "400% 0px", root: null });
  const shown = useCardNear(
    cards,
    "watched",
    false,
    () => heard.push(`${tag} near`),
    () => heard.push(`${tag} far`)
  );
  return (
    <ol ref={setList}>
      <li data-testid="watched" data-turn="watched">
        {String(shown)}
      </li>
    </ol>
  );
}

test("a card that comes near or goes far calls what its page gave it last, also where the page gave it after the card began to listen", () => {
  const control = installIntersectionObserver();
  const heard: string[] = [];
  const view = render(<Watched heard={heard} tag="first" />);
  try {
    view.rerender(<Watched heard={heard} tag="second" />);
    act(() => control.show(screen.getByTestId("watched")));
    expect(near("watched")).toBe("true");
    view.rerender(<Watched heard={heard} tag="third" />);
    act(() => control.away(screen.getByTestId("watched"), 5, document.body));

    expect(near("watched")).toBe("false");
    expect(heard).toEqual(["second near", "third far"]);
  } finally {
    view.unmount();
    control.restore();
  }
});

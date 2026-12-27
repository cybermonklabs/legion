import { afterEach, expect, test } from "bun:test";
import { act, cleanup, type RenderResult, render } from "@testing-library/react";
import { type ReactNode, Suspense, useEffect } from "react";

import {
  type AddressState,
  PageDrawings,
  useAddressReport,
  useDrawing,
  useDrawingClaim,
} from "./drawing";

/**
 * The page's one placing per drawing, read at the provider: who may take it, and when. These rows
 * drive the provider directly, so each case can hold an address at "pending" for as long as it
 * likes, mount its destinations in either order, and act as the reader at an exact moment.
 */

afterEach(() => cleanup());

function nextFrame(): Promise<void> {
  const frame = Promise.withResolvers<void>();
  requestAnimationFrame(() => frame.resolve());
  return frame.promise;
}

/** What each destination answered when the page asked it, in the order it asked. */
type Asked = { who: string; got: boolean }[];

/** A destination of the address, which reports its item and takes the placing once ready. */
function Address({ state, asked }: { state: AddressState | undefined; asked: Asked }): null {
  useAddressReport(state);
  const drawing = useDrawing();
  const claim = useDrawingClaim();
  useEffect(() => {
    if (drawing === 0 || state !== "ready") return;
    asked.push({ got: claim("address") !== null, who: "address" });
  }, [asked, claim, drawing, state]);
  return null;
}

/** The stage: the page's own placing where no address owns the drawing. */
function Stage({ asked }: { asked: Asked }): null {
  const drawing = useDrawing();
  const claim = useDrawingClaim();
  useEffect(() => {
    if (drawing === 0) return;
    asked.push({ got: claim("stage") !== null, who: "stage" });
  }, [asked, claim, drawing]);
  return null;
}

/** Throws while `held.loading` is set, so the boundary above hides the page as the shell does. */
function Hold({ held }: { held: { loading?: Promise<void> } }): null {
  if (held.loading !== undefined) throw held.loading;
  return null;
}

/** The page as the shell draws it: one provider inside the boundary that hides it. A control of
 *  the page is drawn so the reader can be placed somewhere and then taken away. */
function Page({
  children,
  held,
  page,
}: {
  children: ReactNode;
  held: { loading?: Promise<void> };
  page: { current: HTMLElement | null };
}): ReactNode {
  return (
    <Suspense fallback={<p>A page is loading</p>}>
      <Hold held={held} />
      <PageDrawings page={page}>
        <main
          ref={(element) => {
            page.current = element;
          }}
        >
          <button type="button" data-testid="control">
            A control of the page
          </button>
          {children}
        </main>
      </PageDrawings>
    </Suspense>
  );
}

/** Hides the page under its fallback and draws it again, the reader having been on a control the
 *  page then takes away, so the page has nothing of theirs to give back and must place its own. */
async function hideAndDraw(
  view: RenderResult,
  draw: () => ReactNode,
  held: { loading?: Promise<void> }
): Promise<void> {
  const control = document.querySelector<HTMLElement>('[data-testid="control"]');
  await act(async () => control?.focus());
  const code = Promise.withResolvers<void>();
  held.loading = code.promise;
  await act(async () => {
    view.rerender(draw());
  });
  expect(document.body.textContent, "the page was not hidden under its fallback").toContain(
    "A page is loading"
  );
  await act(async () => control?.remove());
  held.loading = undefined;
  await act(async () => {
    code.resolve();
    view.rerender(draw());
  });
  await act(nextFrame);
  await act(nextFrame);
}

test("a pending address keeps the drawing from the stage until it says its item is there", async () => {
  const asked: Asked = [];
  const held: { loading?: Promise<void> } = {};
  const page = { current: null as HTMLElement | null };
  const draw = (state: AddressState): ReactNode => (
    <Page held={held} page={page}>
      <Address asked={asked} state={state} />
      <Stage asked={asked} />
    </Page>
  );
  const view = render(draw("pending"));
  await hideAndDraw(view, () => draw("pending"), held);

  expect(
    asked.filter((each) => each.got),
    "a destination took the drawing while the address was still loading"
  ).toEqual([]);

  await act(async () => view.rerender(draw("ready")));
  await act(nextFrame);
  expect(
    asked.filter((each) => each.got).map((each) => each.who),
    "the address did not take the drawing once its item was there"
  ).toEqual(["address"]);
});

test("an address confirmed missing hands the drawing to the stage", async () => {
  const asked: Asked = [];
  const held: { loading?: Promise<void> } = {};
  const page = { current: null as HTMLElement | null };
  const draw = (state: AddressState): ReactNode => (
    <Page held={held} page={page}>
      <Address asked={asked} state={state} />
      <Stage asked={asked} />
    </Page>
  );
  const view = render(draw("pending"));
  await hideAndDraw(view, () => draw("pending"), held);
  expect(
    asked.filter((each) => each.got),
    "a destination took a pending drawing"
  ).toEqual([]);

  // The view answers without the item: only now may the fallback take the drawing.
  await act(async () => view.rerender(draw("missing")));
  await act(nextFrame);
  await act(nextFrame);
  expect(
    asked.filter((each) => each.got).map((each) => each.who),
    "a confirmed-missing address did not hand the drawing to the stage"
  ).toEqual(["stage"]);
});

test("the address wins whichever of the two mounts first", async () => {
  for (const order of ["address-first", "stage-first"] as const) {
    const asked: Asked = [];
    const held: { loading?: Promise<void> } = {};
    const page = { current: null as HTMLElement | null };
    const both = (state: AddressState): ReactNode =>
      order === "address-first" ? (
        <>
          <Address asked={asked} state={state} />
          <Stage asked={asked} />
        </>
      ) : (
        <>
          <Stage asked={asked} />
          <Address asked={asked} state={state} />
        </>
      );
    const draw = (state: AddressState): ReactNode => (
      <Page held={held} page={page}>
        {both(state)}
      </Page>
    );
    const view = render(draw("ready"));
    await hideAndDraw(view, () => draw("ready"), held);
    expect(
      asked.filter((each) => each.got).map((each) => each.who),
      `the winner changed with the mounting order (${order})`
    ).toEqual(["address"]);
    cleanup();
  }
});

test("a deliberate act gives up a pending address's placing", async () => {
  const asked: Asked = [];
  const held: { loading?: Promise<void> } = {};
  const page = { current: null as HTMLElement | null };
  const draw = (state: AddressState): ReactNode => (
    <Page held={held} page={page}>
      <Address asked={asked} state={state} />
      <Stage asked={asked} />
    </Page>
  );
  const view = render(draw("pending"));
  await hideAndDraw(view, () => draw("pending"), held);

  // The reader presses a key while the address still loads: they have chosen where they are.
  await act(async () => {
    window.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "j" }));
  });
  await act(async () => view.rerender(draw("ready")));
  await act(nextFrame);
  expect(
    asked.map((each) => each.who),
    "the address never asked for the placing, so the refusal below is read from nothing"
  ).toContain("address");
  expect(
    asked.filter((each) => each.got),
    "the address took the placing after the reader had acted"
  ).toEqual([]);
});

test("one missing address among several hands the page's placing over once, when the last one says so", async () => {
  // Two addressed destinations, one drawn inside the other's container, as the decisions body is
  // drawn inside the issue's body: the fallback waits for every address, not the first to answer.
  const asked: Asked = [];
  const held: { loading?: Promise<void> } = {};
  const page = { current: null as HTMLElement | null };
  const draw = (inner: AddressState): ReactNode => (
    <Page held={held} page={page}>
      <section>
        <Address asked={asked} state="missing" />
        <div>
          <Address asked={asked} state={inner} />
        </div>
      </section>
      <Stage asked={asked} />
    </Page>
  );
  const view = render(draw("pending"));
  await hideAndDraw(view, () => draw("pending"), held);
  expect(
    asked.filter((each) => each.got),
    "a destination took the drawing while one address was still loading"
  ).toEqual([]);

  await act(async () => view.rerender(draw("missing")));
  await act(nextFrame);
  await act(nextFrame);
  expect(
    asked.filter((each) => each.got).map((each) => each.who),
    "the stage was not handed the drawing exactly once after every address said it was missing"
  ).toEqual(["stage"]);
});

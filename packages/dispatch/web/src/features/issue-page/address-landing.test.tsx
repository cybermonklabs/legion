import { afterEach, expect, test } from "bun:test";
import { act, cleanup, render } from "@testing-library/react";
import { type ReactNode, Suspense, useCallback, useEffect, useRef } from "react";
import { MemoryRouter } from "react-router-dom";

import { useLandingLifecycle } from "./address-landing";
import { PageDrawings, useDrawing, useDrawingClaim } from "./drawing";

afterEach(() => cleanup());

function nextFrame(): Promise<void> {
  const frame = Promise.withResolvers<void>();
  requestAnimationFrame(() => frame.resolve());
  return frame.promise;
}

/**
 * A view landing on the node its address names through the shared lifecycle, as Decisions, Spec
 * and Verification do: its reads answer after the page is drawn again, and its row arrives then.
 */
function View({ loaded, placed }: { loaded: boolean; placed: string[] }): ReactNode {
  const find = useCallback(
    (id: string) => document.querySelector<HTMLElement>(`[data-probe-row="${id}"]`),
    []
  );
  const place = useCallback(() => {
    placed.push("address");
  }, [placed]);
  useLandingLifecycle({
    acts: undefined,
    drawn: loaded ? "x" : "",
    find,
    id: "x",
    place,
    settled: loaded,
  });
  return loaded ? (
    <div data-node-row="" data-probe-row="x" tabIndex={-1}>
      x
    </div>
  ) : null;
}

/** The stage, as `slots/stage.tsx` asks: only on a drawing, and only for the "stage" placing. */
function Stage({ placed }: { placed: string[] }): null {
  const drawing = useDrawing();
  const claim = useDrawingClaim();
  const drawnFor = useRef(drawing);
  useEffect(() => {
    const again = drawnFor.current !== drawing;
    drawnFor.current = drawing;
    if (again && claim("stage") !== null) placed.push("stage");
  }, [claim, drawing, placed]);
  return null;
}

function Hold({ held }: { held: { loading?: Promise<void> } }): null {
  if (held.loading !== undefined) throw held.loading;
  return null;
}

async function backWhileReadsAreOut(): Promise<string[]> {
  const placed: string[] = [];
  const held: { loading?: Promise<void> } = {};
  const page = { current: null as HTMLElement | null };
  const draw = (loaded: boolean): ReactNode => (
    <MemoryRouter>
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
            <Stage placed={placed} />
            <View loaded={loaded} placed={placed} />
          </main>
        </PageDrawings>
      </Suspense>
    </MemoryRouter>
  );
  // The reader leaves while the view's reads are still out.
  const view = render(draw(false));
  const control = document.querySelector<HTMLElement>('[data-testid="control"]');
  await act(async () => control?.focus());
  const code = Promise.withResolvers<void>();
  held.loading = code.promise;
  await act(async () => view.rerender(draw(false)));
  expect(document.body.textContent).toContain("A page is loading");
  await act(async () => control?.remove());
  held.loading = undefined;
  await act(async () => {
    code.resolve();
    view.rerender(draw(false));
  });
  await act(nextFrame);
  await act(nextFrame);
  // The reads answer with the addressed item.
  await act(async () => view.rerender(draw(true)));
  await act(nextFrame);
  await act(nextFrame);
  await act(async () => view.rerender(draw(true)));
  await act(nextFrame);
  return placed;
}

test("a Back while the view's reads are out keeps the page's placing for the address until its row arrives", async () => {
  expect(
    await backWhileReadsAreOut(),
    "the stage took the placing while the address's item was still loading, or the row took none"
  ).toEqual(["address"]);
});

import { type ReactNode, useCallback } from "react";

/**
 * Hold the box below an approval's question and exchange to the tallest it has drawn, so a
 * document read cannot pull the reader up as a skeleton is replaced by shorter content. The
 * observer measures the drawn child, not the floor. It raises the floor immediately, but lowers
 * it on the next frame after a width change to avoid an observer loop. A new request starts a
 * new floor; the same request keeps it even when a later version is shorter.
 */
export function ApprovalDocumentFloor({
  children,
  per,
}: {
  children: ReactNode;
  per: string;
}): ReactNode {
  // biome-ignore lint/correctness/useExhaustiveDependencies: the request starts a fresh floor.
  const hold = useCallback(
    (box: HTMLDivElement | null) => {
      const drawn = box?.firstElementChild;
      if (box === null || drawn === null || drawn === undefined) {
        return;
      }
      let held = 0;
      let written = 0;
      let width = 0;
      let lowering = 0;
      const write = (floor: number) => {
        written = floor;
        box.style.minHeight = `${floor}px`;
      };
      const watching = new ResizeObserver(() => {
        const size = drawn.getBoundingClientRect();
        if (size.width !== width) {
          width = size.width;
          held = 0;
        }
        held = Math.max(held, size.height);
        cancelAnimationFrame(lowering);
        if (held >= written) {
          write(held);
        } else {
          const floor = held;
          lowering = requestAnimationFrame(() => write(floor));
        }
      });
      watching.observe(drawn);
      return () => {
        cancelAnimationFrame(lowering);
        watching.disconnect();
        box.style.minHeight = "";
      };
    },
    [per]
  );
  return (
    <div className="min-w-0" data-approval-held="" ref={hold}>
      <div>{children}</div>
    </div>
  );
}

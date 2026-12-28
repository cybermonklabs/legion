import { type ReactNode, useLayoutEffect, useRef } from "react";

/**
 * Hold the box below an approval's question and exchange to the tallest it has drawn while its
 * document loads, so a document read cannot pull the reader up as a skeleton is replaced by
 * shorter content. Once the document has settled the floor goes, so the card ends where its
 * content ends. A new request starts a new floor.
 */
export function ApprovalDocumentFloor({
  children,
  per,
  settled,
}: {
  children: ReactNode;
  per: string;
  settled: boolean;
}): ReactNode {
  const boxRef = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const box = boxRef.current;
    const drawn = box?.firstElementChild;
    if (box === null || drawn === null || drawn === undefined) {
      return;
    }
    if (settled) {
      const release = requestAnimationFrame(() => {
        box.style.minHeight = "";
      });
      return () => cancelAnimationFrame(release);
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
    };
  }, [per, settled]);
  return (
    <div className="min-w-0" data-approval-held="" ref={boxRef}>
      <div>{children}</div>
    </div>
  );
}

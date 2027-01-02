import { type ReactNode, useLayoutEffect, useRef } from "react";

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
  // biome-ignore lint/correctness/useExhaustiveDependencies: `per` is the trigger: another request starts the floor afresh, and the effect reads the document's height from the box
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

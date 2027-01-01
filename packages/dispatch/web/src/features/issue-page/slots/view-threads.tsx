import { lazy, type ReactNode, Suspense, useEffect, useLayoutEffect, useState } from "react";

import { useKeymapScope } from "../../shell/keymap";
import { INBOX_PHONE_VIEWPORT_QUERY, useMediaQuery } from "../../shell/useDialog";
import type { ViewSlotProps } from "./stage";

const ThreadsTab = lazy(() => import("../../issue-threads/ThreadsTab"));

const LEAST_HEIGHT_PX = 360;

function useWindowRest(box: HTMLElement | null, on: boolean): number | undefined {
  const [top, setTop] = useState<number>();
  useLayoutEffect(() => {
    if (box === null || !on) return;
    const measure = () => setTop(Math.max(0, box.getBoundingClientRect().top + window.scrollY));
    measure();
    const above = new ResizeObserver(measure);
    above.observe(document.body);
    window.addEventListener("resize", measure);
    return () => {
      above.disconnect();
      window.removeEventListener("resize", measure);
    };
  }, [box, on]);
  return on ? top : undefined;
}

export function ViewThreadsSlot({ issue, onAddressDrawn, route }: ViewSlotProps): ReactNode {
  useEffect(() => onAddressDrawn(false), [onAddressDrawn]);
  useKeymapScope("threads");
  const phone = useMediaQuery(INBOX_PHONE_VIEWPORT_QUERY);
  const [box, setBox] = useState<HTMLDivElement | null>(null);
  const top = useWindowRest(box, !phone);
  return (
    <div
      className="flex min-w-0 flex-col"
      data-issue-threads-view=""
      ref={setBox}
      style={
        top === undefined
          ? undefined
          : { height: `max(${LEAST_HEIGHT_PX}px, calc(100dvh - ${top}px))` }
      }
    >
      <Suspense fallback={null}>
        <ThreadsTab
          conversationLink
          issueKey={issue.key}
          priorities={{
            priority: issue.priority,
            priority_from: issue.priority_from ?? null,
            resolved_priority: issue.resolved_priority ?? null,
          }}
          record={route.kind === "threads" ? route.record : undefined}
          title={issue.title}
        />
      </Suspense>
    </div>
  );
}

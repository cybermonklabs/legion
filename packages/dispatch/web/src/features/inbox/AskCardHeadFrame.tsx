import type { ComponentProps, ReactNode } from "react";

import { AskFrameHead } from "./AskFrameHead";
import { AskThread } from "./AskThread";
import { AskThreadDisclosure } from "./AskThreadDisclosure";
import { provideAskThreadViews } from "./ask-thread-part";
import { PaneCardColumn } from "./pane-card-column";
import type { PaneScroll } from "./pane-scroll";
import { useAskSnoozeState } from "./useAskSnooze";

provideAskThreadViews({ AskThread, AskThreadDisclosure });

export interface AskCardHeadFrameProps
  extends Omit<ComponentProps<typeof AskFrameHead>, "snoozeState"> {
  bodyClassName: string;
  children: ReactNode;
  pane: PaneScroll | null;
  snooze: {
    readonly askId: string;
    readonly on: boolean;
    readonly until: string | null | undefined;
  };
}

export function AskCardHeadFrame({
  bodyClassName,
  children,
  pane,
  snooze,
  ...head
}: AskCardHeadFrameProps): ReactNode {
  const snoozeState = useAskSnoozeState(snooze.askId, snooze.on, snooze.until);
  const framed = (
    <>
      <AskFrameHead {...head} key={head.ask.id} snoozeState={snoozeState} />
      <div className={bodyClassName}>{children}</div>
    </>
  );
  return pane === null ? framed : <PaneCardColumn pane={pane}>{framed}</PaneCardColumn>;
}

export type AskCardHeadFrameComponent = typeof AskCardHeadFrame;

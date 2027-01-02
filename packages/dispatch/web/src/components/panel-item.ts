import type { MouseEvent, ReactNode, RefObject } from "react";

import type { ControlName } from "./control-names";

export interface PanelItemProps {
  readonly "aria-describedby"?: string;
  readonly "aria-disabled"?: true;
  readonly "aria-expanded": boolean;
  readonly "aria-haspopup": "dialog";
  readonly "aria-label"?: string;
  readonly children: ReactNode;
  readonly "data-control": ControlName;
  readonly "data-dd-action-name"?: string;
  readonly onClick: (event: MouseEvent<HTMLElement>) => void;
  readonly ref: RefObject<HTMLElement | null>;
}

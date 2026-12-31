import { SegmentedControl as DesignSegmentedControl, type Segment } from "@legion/design/ui";
import type { ReactNode } from "react";

import { CONTROL, type ControlSize } from "./control-names";

export interface SegmentedControlProps {
  readonly label: string;
  readonly narrow?: boolean;
  readonly onChange: (value: string) => void;
  readonly parts: readonly [Segment, Segment, ...Segment[]];
  readonly size?: ControlSize;
  readonly value: string;
}

export function SegmentedControl(props: SegmentedControlProps): ReactNode {
  return <DesignSegmentedControl {...props} data-control={CONTROL.segmentedControl} />;
}

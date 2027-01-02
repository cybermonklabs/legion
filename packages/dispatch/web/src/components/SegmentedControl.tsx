import { SegmentedControl as DesignSegmentedControl, type Segment } from "@legion/design/ui";
import type { ReactNode } from "react";

import { CONTROL, type ControlSize } from "./control-names";

export interface SegmentedControlProps<Value extends string = string> {
  readonly label: string;
  readonly narrow?: boolean;
  readonly onChange: (value: NoInfer<Value>) => void;
  readonly parts: readonly [Segment<Value>, Segment<Value>, ...Segment<Value>[]];
  readonly size?: ControlSize | "page";
  readonly value: NoInfer<Value>;
}

export function SegmentedControl<Value extends string>(
  props: SegmentedControlProps<Value>
): ReactNode {
  return <DesignSegmentedControl {...props} data-control={CONTROL.segmentedControl} />;
}

import {
  SegmentedControl as DesignSegmentedControl,
  type SegmentedControlProps as DesignSegmentedControlProps,
} from "@legion/design/ui";
import type { ReactNode } from "react";

import { CONTROL } from "./control-names";

export type SegmentedControlProps<Value extends string = string> = Omit<
  DesignSegmentedControlProps<Value>,
  "size"
> & { readonly size?: "comfortable" | "page" };

export function SegmentedControl<Value extends string>(
  props: SegmentedControlProps<Value>
): ReactNode {
  return <DesignSegmentedControl {...props} data-control={CONTROL.segmentedControl} />;
}

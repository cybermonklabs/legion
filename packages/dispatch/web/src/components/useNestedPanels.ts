import { useEffect, useState } from "react";

export interface NestedPanel {
  readonly onOpenChange: (open: boolean) => void;
  readonly open: boolean;
}

export function useNestedPanels<Name extends string>(open: boolean): (name: Name) => NestedPanel {
  const [current, setCurrent] = useState<Name | undefined>(undefined);
  useEffect(() => {
    if (!open) setCurrent(undefined);
  }, [open]);
  return (name) => ({
    onOpenChange: (next) => setCurrent((was) => (next ? name : was === name ? undefined : was)),
    open: open && current === name,
  });
}

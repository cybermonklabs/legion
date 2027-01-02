import {
  type ComponentType,
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useMemo,
  useState,
} from "react";

import type { ShellMountId } from "./ids.generated";

export type ShellMountPlace = "status-corner" | "overlay" | "signed-in" | "signed-out";

export const SIGN_IN_NOTE_ID = "sign-in-note";

export interface ShellMountContribution {
  readonly id: ShellMountId;
  readonly Mount: ComponentType;
  readonly order: number;
  readonly place: ShellMountPlace;
}

interface OpenMounts {
  readonly open: ReadonlySet<ShellMountId>;
  readonly setOpen: (id: ShellMountId, open: boolean) => void;
}

const OpenMountsContext = createContext<OpenMounts | undefined>(undefined);

export function ShellMountProvider({ children }: { children: ReactNode }): ReactNode {
  const [open, setOpenMounts] = useState<ReadonlySet<ShellMountId>>(new Set());
  const setOpen = useCallback((id: ShellMountId, opens: boolean) => {
    setOpenMounts((before) => {
      const after = new Set(before);
      if (opens) after.add(id);
      else after.delete(id);
      return after;
    });
  }, []);
  const mounts = useMemo(() => ({ open, setOpen }), [open, setOpen]);
  return <OpenMountsContext.Provider value={mounts}>{children}</OpenMountsContext.Provider>;
}

export function useShellMount(
  id: ShellMountId
): readonly [open: boolean, setOpen: (open: boolean) => void] {
  const mounts = useContext(OpenMountsContext);
  if (mounts === undefined) throw new Error(`The shell mount "${id}" has no ShellMountProvider`);
  const { open, setOpen } = mounts;
  return [open.has(id), useCallback((opens: boolean) => setOpen(id, opens), [id, setOpen])];
}

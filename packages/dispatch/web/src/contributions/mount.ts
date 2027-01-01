// A shell mount: a feature's drawer, dialog or host, which the shell draws at one place of the
// frame. Each `*.mount.tsx` file of a feature exports `contribution`, whose `id`, `order` and
// `place` are literals and whose `Mount` is a component with no props.
// web/scripts/contributions/kinds/mount.ts reads the literals and writes mounts.generated.ts, which
// app.tsx draws place by place in the order of `order`. A mount registers its own `global` key
// bindings with `useKeymap`, so the binding that opens a dialog stands beside the dialog.

import {
  type ComponentType,
  createContext,
  createElement,
  type ReactNode,
  useCallback,
  useContext,
  useMemo,
  useState,
} from "react";

import type { ShellMountId } from "./ids.generated";

export type { ShellMountId } from "./ids.generated";

/**
 * Where the shell draws a mount:
 * - `status-corner`: in the status corner, before the frame's connection notice.
 * - `overlay`: over the frame, after the margin column.
 * - `signed-in`: once for a signed-in person, inside the keymap's provider.
 * - `signed-out`: on the sign-in page.
 */
export type ShellMountPlace = "status-corner" | "overlay" | "signed-in" | "signed-out";

export interface ShellMountContribution {
  readonly id: ShellMountId;
  /** Its place among the mounts of its place: lower first. */
  readonly order: number;
  readonly place: ShellMountPlace;
  readonly Mount: ComponentType;
}

export type SetShellMountOpen = (open: boolean | ((open: boolean) => boolean)) => void;

interface ShellMountState {
  readonly open: Readonly<Partial<Record<ShellMountId, true>>>;
  readonly setOpen: (id: ShellMountId, open: boolean | ((open: boolean) => boolean)) => void;
}

const ShellMountContext = createContext<ShellMountState | undefined>(undefined);

/** Holds whether each mount is open, one boolean per mount id, for the shell and its mounts. */
export function ShellMountProvider({ children }: { children: ReactNode }): ReactNode {
  const [open, setOpenState] = useState<Readonly<Partial<Record<ShellMountId, true>>>>({});
  const setOpen = useCallback<ShellMountState["setOpen"]>((id, next) => {
    setOpenState((current) => {
      const was = current[id] === true;
      const now = typeof next === "function" ? next(was) : next;
      if (now === was) return current;
      const changed = { ...current };
      if (now) changed[id] = true;
      else delete changed[id];
      return changed;
    });
  }, []);
  const value = useMemo(() => ({ open, setOpen }), [open, setOpen]);
  return createElement(ShellMountContext.Provider, { value }, children);
}

/**
 * Whether the mount `id` is open, and its setter. A mount reads and changes its own state with it,
 * and so does a control of the frame's navigation that opens a mount.
 */
export function useShellMount(
  id: ShellMountId
): readonly [open: boolean, setOpen: SetShellMountOpen] {
  const state = useContext(ShellMountContext);
  if (state === undefined) {
    throw new Error(`useShellMount("${id}") runs outside the shell's ShellMountProvider`);
  }
  const { open, setOpen } = state;
  const set = useCallback<SetShellMountOpen>((next) => setOpen(id, next), [id, setOpen]);
  return [open[id] === true, set];
}

const SignInLinkWords = createContext<string | undefined>(undefined);

/** The sign-in page gives its `signed-out` mounts the id that its sign-in link is described by. */
export function SignInLinkWordsProvider({
  children,
  id,
}: {
  children: ReactNode;
  id: string;
}): ReactNode {
  return createElement(SignInLinkWords.Provider, { value: id }, children);
}

/** The id of the words that describe the sign-in link, on the sign-in page; else undefined. */
export function useSignInLinkWordsId(): string | undefined {
  return useContext(SignInLinkWords);
}

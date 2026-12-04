import { createContext, type ReactNode, useContext } from "react";

/** Whether the surfaces drawn under it are in front of the reader: `true` outside every
 *  `ShownSurfaces`. */
const SurfaceShown = createContext(true);

/**
 * Says whether the surfaces drawn inside it are in front of the reader: `false` for a part a page
 * keeps mounted while it hides it, as the issue page keeps each tab it has opened and hides every
 * one but the tab shown. A surface drawn for a subject inside a hidden part is drawn for none
 * (`useKeyedWrite`'s `drawnFor`), so a kept write of that subject is said by a surface the reader
 * can see. A part inside a hidden part is hidden, whatever it says of itself.
 */
export function ShownSurfaces({
  children,
  shown,
}: {
  readonly children: ReactNode;
  readonly shown: boolean;
}): ReactNode {
  const around = useContext(SurfaceShown);
  return <SurfaceShown.Provider value={around && shown}>{children}</SurfaceShown.Provider>;
}

/** Whether the surface is drawn where the reader can see it: `false` inside a
 *  `ShownSurfaces shown={false}`, and `true` elsewhere. */
export function useSurfaceShown(): boolean {
  return useContext(SurfaceShown);
}

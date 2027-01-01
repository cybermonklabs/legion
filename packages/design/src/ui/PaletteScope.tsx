import { createContext, type ReactNode, useContext } from "react";

const PaletteName = createContext<string | null>(null);

export interface PaletteScopeProps {
  readonly name: string | null;
  readonly children: ReactNode;
}

export function PaletteScope({ name, children }: PaletteScopeProps) {
  const ends = useContext(PaletteName) !== null && name === null;
  return (
    <PaletteName.Provider value={name}>
      {ends ? <div className="contents text-text">{children}</div> : children}
    </PaletteName.Provider>
  );
}

export function PaletteEnd({ children }: Pick<PaletteScopeProps, "children">) {
  return <PaletteName.Provider value={null}>{children}</PaletteName.Provider>;
}

export function usePaletteMark(): { readonly "data-palette"?: string } {
  const name = useContext(PaletteName);
  return name === null ? {} : { "data-palette": name };
}

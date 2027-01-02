import { type ReactNode, useContext, useState } from "react";
import { PanelPressed } from "./KeptPanel";

export function StillWhilePressed({ children }: { readonly children: ReactNode }): ReactNode {
  const pressed = useContext(PanelPressed);
  const [drawn, setDrawn] = useState(children);
  if (!pressed && drawn !== children) setDrawn(children);
  return pressed ? drawn : children;
}

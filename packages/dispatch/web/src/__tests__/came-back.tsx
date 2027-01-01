import { render } from "@testing-library/react";
import { createRef } from "react";

import { PlaceAfterBack } from "../features/shell/PlaceAfterBack";

export function comeBackFromAnotherPage(): () => void {
  const { state } = window.history;
  const main = createRef<HTMLElement>();
  const at = (idx: number, pathname: string) => {
    window.history.replaceState({ idx, key: pathname }, "");
    return <PlaceAfterBack main={main} pathname={pathname} />;
  };
  const shell = render(at(0, "/left"));
  shell.rerender(at(1, "/inbox"));
  shell.rerender(at(0, "/left"));
  return () => {
    shell.unmount();
    window.history.replaceState(state, "");
  };
}

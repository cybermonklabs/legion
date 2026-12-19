import { importWhenOnline } from "../shell/DeploymentResilience";

let styles: Promise<unknown> | undefined;
let loaded = false;

export function loadEditorStyles(): Promise<unknown> {
  styles ??= importWhenOnline(() => import("@legion/proof-editor/style.css")).then((sheet) => {
    loaded = true;
    return sheet;
  });
  return styles;
}

export function editorStylesLoaded(): boolean {
  return loaded;
}

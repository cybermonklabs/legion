import { importWhenOnline } from "../shell/DeploymentResilience";

let styles: Promise<unknown> | undefined;

export function loadEditorStyles(): Promise<unknown> {
  styles ??= importWhenOnline(() => import("@legion/proof-editor/style.css"));
  return styles;
}

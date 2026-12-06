import { importWhenOnline } from "../shell/DeploymentResilience";

let styles: Promise<unknown> | undefined;
let loaded = false;

/** Loads the editor's stylesheet (`@legion/proof-editor/style.css`) once for the page, through
 *  `importWhenOnline`, and hands every caller that one load: the live editor waits for it before
 *  it builds (`editor.ts`), and `DocumentView` before it draws. */
export function loadEditorStyles(): Promise<unknown> {
  styles ??= importWhenOnline(() => import("@legion/proof-editor/style.css")).then((sheet) => {
    loaded = true;
    return sheet;
  });
  return styles;
}

/** Whether the page's load of the editor's stylesheet (`loadEditorStyles`) has resolved: what a
 *  caller that must answer in this task reads, as `loadedEngine` is for the Markdown engine. It
 *  starts no load of its own. */
export function editorStylesLoaded(): boolean {
  return loaded;
}

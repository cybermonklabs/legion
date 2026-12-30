import { prosePluginsCtx, rootAttrsCtx, rootDOMCtx } from "@milkdown/core";
import type { Ctx } from "@milkdown/ctx";
import { Plugin, PluginKey } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";

const MILKDOWNS_CONTAINER = "MILKDOWN_VIEW_CLEAR$";

const viewContainerKey = new PluginKey("proof-editor-view-container");

function isMilkdownsContainer(plugin: Plugin): boolean {
  const key = plugin.spec.key as unknown as { key?: string } | undefined;
  return key?.key === MILKDOWNS_CONTAINER;
}

export function keepTheEditableInItsBox(ctx: Ctx, view: EditorView): void {
  let box: HTMLElement | undefined;
  const ours = new Plugin({
    key: viewContainerKey,
    view: (editorView) => {
      const { dom } = editorView;
      if (box === undefined || dom.parentNode !== box) {
        box = dom.ownerDocument.createElement("div");
        box.className = "milkdown";
        for (const [name, value] of Object.entries(ctx.get(rootAttrsCtx))) {
          box.setAttribute(name, value);
        }
        dom.parentNode?.replaceChild(box, dom);
        box.appendChild(dom);
        ctx.set(rootDOMCtx, box);
      }
      const container = box;
      return {
        destroy: () => {
          queueMicrotask(() => {
            if (editorView.isDestroyed) container.remove();
          });
        },
      };
    },
  });
  const replaced = (plugins: readonly Plugin[], where: string): Plugin[] => {
    const at = plugins.findIndex(isMilkdownsContainer);
    if (at === -1) {
      throw new Error(`${where} holds no ${MILKDOWNS_CONTAINER} plugin of Milkdown's to replace`);
    }
    return plugins.map((plugin, index) => (index === at ? ours : plugin));
  };
  ctx.set(prosePluginsCtx, replaced(ctx.get(prosePluginsCtx), "prosePluginsCtx"));
  view.updateState(
    view.state.reconfigure({ plugins: replaced(view.state.plugins, "the editor's state") })
  );
}

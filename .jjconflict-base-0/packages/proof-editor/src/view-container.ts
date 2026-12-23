import { prosePluginsCtx, rootAttrsCtx, rootDOMCtx } from "@milkdown/core";
import type { Ctx } from "@milkdown/ctx";
import { Plugin, PluginKey } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";

/** The key string of Milkdown's own container plugin: `@milkdown/core` makes its key as
 *  `new PluginKey("MILKDOWN_VIEW_CLEAR")`, and ProseMirror spells a key's first use of a name
 *  with a `$` after it. */
const MILKDOWNS_CONTAINER = "MILKDOWN_VIEW_CLEAR$";

const viewContainerKey = new PluginKey("proof-editor-view-container");

/** Whether `plugin` is Milkdown's own container plugin. */
function isMilkdownsContainer(plugin: Plugin): boolean {
  // `PluginKey` keeps the string ProseMirror files a plugin under in a field its declarations
  // leave out, and Milkdown exports neither the plugin nor its key: the string is the one name
  // the plugin can be found by.
  const key = plugin.spec.key as unknown as { key?: string } | undefined;
  return key?.key === MILKDOWNS_CONTAINER;
}

/**
 * Puts `view`'s editable in a `div.milkdown` container of this module's own, in place of the one
 * Milkdown's `MILKDOWN_VIEW_CLEAR` plugin keeps it in (`@milkdown/core`'s `editor-view.ts`), and
 * keeps it there across every change of the editor's plugin set. Called once, right after the
 * view exists.
 *
 * Why Milkdown's plugin goes. ProseMirror destroys every plugin's view at each change of the
 * plugin set and makes it again: the binding's adoption, the peer cursors, a host's own plugin.
 * The view of Milkdown's plugin takes the editable out of its container as it is destroyed, and
 * removes the container. Its next view makes a new container and wraps the editable in it again.
 * The editable leaves the document for that moment, and the browser blurs it. When the focus
 * comes back, ProseMirror's focus handler sets a 20 ms timer that writes the editor's selection
 * over the DOM's. A key the reader pressed in the meantime has moved the DOM's caret, and the
 * timer moves it back before ProseMirror has read the move: the key is lost. Measured in CI's
 * Chromium: the caret-label row of Dispatch's `e2e/issue-page-i.e2e.ts` pressed End 17 to 20 ms
 * after the peer cursors went in, and the caret stayed at the line's start.
 *
 * What goes in its place. Its view wraps the editable as Milkdown's does where the editable does
 * not stand in this plugin's container, and moves nothing where it does. The first view finds
 * the editable unwrapped, as Milkdown's destroy leaves it, and wraps it once: at construction,
 * with the root hidden and nothing focused. Every later change of the plugin set makes a view
 * that finds the editable in place. Its destroy moves nothing either. It removes the container
 * once the editor's view itself is destroyed, whose own `destroy()` has emptied the container by
 * then. A change of the plugin set makes the next view in the same task, so a microtask finds the
 * editor's view still live and the container stays.
 *
 * The plugin is replaced in `prosePluginsCtx` as well as on the view, because Milkdown's collab
 * service draws the view's plugins from there as it connects and disconnects. A Milkdown whose
 * editor holds no plugin of that key throws here, so an upgrade that renames it fails this
 * package's tests rather than leaving the lost keys in place.
 */
export function keepTheEditableInItsBox(ctx: Ctx, view: EditorView): void {
  /** The container this plugin last made for `view`. */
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

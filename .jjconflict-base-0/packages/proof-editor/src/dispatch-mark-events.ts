import { Plugin, PluginKey } from "@milkdown/kit/prose/state";
import { $prose } from "@milkdown/kit/utils";
import { opensLinkOn } from "./dispatch-link-open";
import { markIdAt } from "./record-mark-target";

const markEventsKey = new PluginKey("dispatch-mark-events");

export interface MarkEventsOptions {
  onMarkClick?: (markId: string) => void;
  onMarkHover?: (markId: string | null) => void;
}

export const dispatchMarkEventsPlugin = (options: MarkEventsOptions) =>
  $prose(
    () =>
      new Plugin({
        key: markEventsKey,
        props: {
          handleClick(view, _pos, event) {
            if (opensLinkOn(view, event)) return false;
            const id = markIdAt(view, event.target);
            if (id && options.onMarkClick) options.onMarkClick(id);
            return false;
          },
          handleDOMEvents: {
            mouseover(view, event) {
              const id = markIdAt(view, event.target);
              if (id && options.onMarkHover) options.onMarkHover(id);
              return false;
            },
            mouseout(view, event) {
              const from = markIdAt(view, event.target);
              const relatedTarget = event instanceof MouseEvent ? event.relatedTarget : null;
              const to = markIdAt(view, relatedTarget);
              if (from && from !== to && options.onMarkHover) options.onMarkHover(null);
              return false;
            },
          },
        },
      })
  );

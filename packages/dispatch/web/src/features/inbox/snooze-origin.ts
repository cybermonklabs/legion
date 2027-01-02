import { ownStopOf } from "../../components/focus-place";
import type { ListPaneState } from "../../components/list-pane/ListPane";
import { PANE_SCROLLER_SELECTOR } from "../../components/list-pane/ReadingView";
import type { ListRow } from "../../components/list-pane/selection-place";
import { EMPTY_ATTRIBUTE, ROW_SELECTOR } from "./inbox-row";
import type { SnoozeFocus } from "./SnoozeControl";

const DRAWN_STOP = `:is(${ROW_SELECTOR}, [${EMPTY_ATTRIBUTE}])`;

function takesFocus(target: HTMLElement | null): target is HTMLElement {
  return (
    target?.isConnected === true &&
    !target.matches(":disabled") &&
    target.closest("[hidden], [inert]") === null
  );
}

export function snoozeOrigin<Row extends ListRow>({
  paneScroller,
  refs,
  rowAround,
}: Pick<ListPaneState<Row>, "paneScroller" | "refs" | "rowAround">): SnoozeFocus {
  const active = document.activeElement;
  const origin = active instanceof HTMLElement && active !== document.body ? active : null;
  const row = rowAround(active);
  return {
    get current() {
      if (takesFocus(origin)) return origin;
      if (takesFocus(row)) return row;
      const region = refs.region.current;
      const stop = region?.querySelector<HTMLElement>(DRAWN_STOP) ?? null;
      if (takesFocus(stop)) return stop;
      const reader =
        paneScroller() ?? region?.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR) ?? null;
      if (reader !== null) return reader;
      const list = refs.listScroller.current ?? region;
      return list === null ? null : ownStopOf(list);
    },
  };
}

import { Component, type ReactNode, type RefObject, useLayoutEffect, useRef } from "react";

interface LayoutFlip {
  readonly searchFocused: boolean;
}

interface SearchFocusBeforeLayoutProps {
  readonly flip: RefObject<LayoutFlip | null>;
  readonly phonePage: boolean;
  readonly search: RefObject<HTMLInputElement | null>;
}

class SearchFocusBeforeLayout extends Component<
  SearchFocusBeforeLayoutProps,
  object,
  LayoutFlip | null
> {
  getSnapshotBeforeUpdate({
    phonePage,
  }: Readonly<SearchFocusBeforeLayoutProps>): LayoutFlip | null {
    if (phonePage === this.props.phonePage) return null;
    const box = this.props.search.current;
    return { searchFocused: box !== null && document.activeElement === box };
  }

  componentDidUpdate(
    _before: Readonly<SearchFocusBeforeLayoutProps>,
    _state: Readonly<object>,
    flip: LayoutFlip | null
  ): void {
    if (flip !== null) this.props.flip.current = flip;
  }

  render(): ReactNode {
    return null;
  }
}

/**
 * Hands search focus to the box in the new layout, or to the visible control that replaces it.
 * Read the focus while the old search box is still mounted (`SearchFocusBeforeLayout`, which this
 * returns for the caller to draw). The phone list only draws its search box while search is open.
 */
export function useSearchFocusAcrossLayouts(
  phonePage: boolean,
  search: RefObject<HTMLInputElement | null>,
  phoneSearching: boolean,
  setPhoneSearching: (open: boolean) => void,
  fallbackFocus: (() => HTMLElement | null) | undefined
): ReactNode {
  const heldFocus = useRef(false);
  const flip = useRef<LayoutFlip | null>(null);
  useLayoutEffect(() => {
    const flipped = flip.current;
    if (flipped !== null) {
      flip.current = null;
      heldFocus.current = flipped.searchFocused;
    }
    if (!heldFocus.current) return;
    if (fallbackFocus !== undefined) {
      const stop = fallbackFocus();
      if (stop === null) return;
      heldFocus.current = false;
      stop.focus({ preventScroll: true });
      return;
    }
    if (phonePage && !phoneSearching) {
      setPhoneSearching(true);
      return;
    }
    heldFocus.current = false;
    search.current?.focus();
  });
  return <SearchFocusBeforeLayout flip={flip} phonePage={phonePage} search={search} />;
}

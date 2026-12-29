import { type RefObject, useCallback, useEffect, useMemo, useRef } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { abortOnReaderAct } from "../../components/reader-acts";
import { parseIssuePath } from "../refs/page-routes";
import { bringOnScreen } from "./identity-block";
import { issueAddress, presetPath } from "./issue-address";

interface Walk {
  readonly advance: () => void;
}

let walker: Walk | undefined;

let owed: AbortController | undefined;

function owe(): void {
  owed?.abort();
  const press = abortOnReaderAct(() => {
    if (owed === press) owed = undefined;
  });
  owed = press;
}

function settle(): void {
  owed?.abort();
  owed = undefined;
}

const ITEM_PREFIX = "dashboard-item-";

interface Stood {
  readonly key: string;
  readonly order: readonly string[];
}

function nextWaiting(
  keys: readonly string[],
  stood: Stood | undefined
): { readonly key: string; readonly wrapped: boolean } | undefined {
  const first = keys.at(0);
  if (first === undefined) return undefined;
  if (stood === undefined) return { key: first, wrapped: false };
  const at = keys.indexOf(stood.key);
  if (at !== -1) {
    const next = keys.at(at + 1);
    return next === undefined ? { key: first, wrapped: true } : { key: next, wrapped: false };
  }
  const after = stood.order
    .slice(stood.order.indexOf(stood.key) + 1)
    .find((key) => keys.includes(key));
  return after === undefined ? { key: first, wrapped: true } : { key: after, wrapped: false };
}

function itemOf(box: HTMLElement | null, key: string): HTMLElement | null {
  const wanted = `${ITEM_PREFIX}${key}`;
  for (const item of box?.querySelectorAll<HTMLElement>(`[data-testid^="${ITEM_PREFIX}"]`) ?? []) {
    if (item.dataset.testid === wanted) return item;
  }
  return null;
}

export function useWaitingWalk({
  active,
  drawn,
  items,
  loaded,
  setDrawn,
  step,
}: {
  active: boolean;
  drawn: number;
  items: readonly { readonly id: string; readonly kind: string }[];
  loaded: boolean;
  setDrawn: (count: number) => void;
  step: number;
}): RefObject<HTMLDivElement | null> {
  const box = useRef<HTMLDivElement>(null);
  const keys = useMemo(() => items.map((item) => `${item.kind}-${item.id}`), [items]);
  const stood = useRef<Stood | undefined>(undefined);
  const latest = useRef({ drawn, keys, loaded, setDrawn });
  latest.current = { drawn, keys, loaded, setDrawn };
  const advance = useCallback(() => {
    const now = latest.current;
    if (!now.loaded) {
      if (owed === undefined) owe();
      return;
    }
    const next = nextWaiting(now.keys, stood.current);
    if (next === undefined) {
      settle();
      return;
    }
    const at = now.keys.indexOf(next.key);
    if (at >= now.drawn) now.setDrawn(Math.ceil((at + 1) / step) * step);
    else if (next.wrapped && now.drawn > step) now.setDrawn(step);
    const item = itemOf(box.current, next.key);
    if (item === null) {
      if (owed === undefined) owe();
      return;
    }
    item.tabIndex = -1;
    item.focus({ preventScroll: true });
    bringOnScreen(item);
    settle();
  }, [step]);
  useEffect(() => {
    if (!active) return;
    const mine: Walk = { advance };
    walker = mine;
    return () => {
      if (walker === mine) walker = undefined;
    };
  }, [active, advance]);
  useEffect(() => {
    const list = box.current;
    if (!active || list === null) return;
    const stand = (event: FocusEvent) => {
      const item =
        event.target instanceof Element
          ? event.target.closest<HTMLElement>(`[data-testid^="${ITEM_PREFIX}"]`)
          : null;
      const key = item?.dataset.testid?.slice(ITEM_PREFIX.length);
      if (key !== undefined) stood.current = { key, order: latest.current.keys };
    };
    list.addEventListener("focusin", stand);
    return () => list.removeEventListener("focusin", stand);
  }, [active]);
  useEffect(() => {
    if (active && loaded && owed !== undefined) advance();
  });
  return box;
}

function useOnDashboard(): boolean {
  const { hash, pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  const address = route === undefined ? undefined : issueAddress(route, search, hash, undefined);
  return address?.preset === "dashboard" && address.target === undefined;
}

export function WaitingPressHold(): null {
  const onDashboard = useOnDashboard();
  useEffect(() => {
    if (!onDashboard) settle();
  }, [onDashboard]);
  useEffect(() => settle, []);
  return null;
}

export function useWaitingPress(issueKey: string): () => void {
  const navigate = useNavigate();
  const onDashboard = useOnDashboard();
  return () => {
    if (!onDashboard) {
      owe();
      navigate(presetPath(issueKey, "dashboard"));
    } else if (walker === undefined) owe();
    else walker.advance();
  };
}

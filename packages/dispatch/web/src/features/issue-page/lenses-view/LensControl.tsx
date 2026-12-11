import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type KeyboardEvent,
  type ReactNode,
  useEffect,
  useLayoutEffect,
  useReducer,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";

import {
  pageFailedText,
  pageHeaderControl,
  pageMenu,
  pageMenuItem,
  pageStatusProgressText,
} from "../../../theme/classes";
import { pageMutedText } from "../../../theme/shell-classes";
import { roveFocus } from "../../shell/roving";
import { useKeyedWrite } from "../../writes/useKeyedWrite";
import type { OutlineHost } from "../outline/outline-source";
import { authorText, pageChrome } from "../page-structure";
import { LENS_WORDS } from "../page-words";
import { FailedReadLine } from "../slots/failed-read-line";
import {
  defaultLensApi,
  type LensApi,
  type LensInvoked,
  type LensKindRead,
  lensKindsQuery,
  nodeLensesQuery,
} from "./lens-api";
import {
  type LensLanding,
  type LensPlacement,
  type LensTarget,
  lensCatalogueState,
  lensControlEligible,
  lensGraphHref,
  lensInvokeReducer,
  lensLanding,
} from "./lens-model";

export interface LensControlProps {
  /** The target's canonical owning issue, including for a child or another issue's node. */
  readonly issueKey: string;
  readonly target: LensTarget;
  readonly view: OutlineHost;
  readonly placement?: LensPlacement;
  readonly triggeredBy?: string;
  readonly api?: LensApi;
  /** Replace the default exact node-lenses refresh when the host owns the displayed read. */
  readonly reread?: (address: string) => Promise<unknown>;
  /** Reveals the new lens, including later child pages, after the single refresh completes. */
  readonly onLanded?: (landing: LensLanding, invoked: LensInvoked | null) => void;
  readonly tabStop?: boolean;
}

/** Admission happens before mounting hooks: non-target kinds send no catalogue read or write. */
export function LensControl(props: LensControlProps): ReactNode {
  return lensControlEligible(props.target) ? <EligibleLensControl {...props} /> : null;
}

/** Graph owns the surrounding menu; mounting these items is the lazy catalogue read. */
export function LensMenuItems(props: LensControlProps & { readonly close: () => void }): ReactNode {
  return lensControlEligible(props.target) ? (
    <EligibleLensControl {...props} menuItemsOnly />
  ) : null;
}

function EligibleLensControl({
  api: lensApi = defaultLensApi,
  issueKey,
  close,
  onLanded,
  menuItemsOnly = false,
  placement = "row",
  reread,
  tabStop = true,
  target,
  triggeredBy,
  view,
}: LensControlProps & {
  readonly close?: () => void;
  readonly menuItemsOnly?: boolean;
}): ReactNode {
  const client = useQueryClient();
  const [open, setOpen] = useState(menuItemsOnly);
  const [state, dispatch] = useReducer(lensInvokeReducer, { phase: "lens-invoke/idle" });
  const wrapper = useRef<HTMLDivElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const menu = useRef<HTMLDivElement>(null);
  const focusMenu = useRef(false);
  const sending = useRef(false);
  const mounted = useRef(true);
  const catalogue = useQuery({ ...lensKindsQuery(lensApi), enabled: open });
  const kinds = catalogue.data === undefined ? undefined : (catalogue.data.items ?? []);
  const catalogueState = lensCatalogueState(kinds, catalogue.error, catalogue.isFetching);
  const write = useKeyedWrite<LensInvoked, LensKindRead>({
    inline: true,
    issue: issueKey,
    label: (kind) => `${LENS_WORDS.act}: ${kind.words}`,
    method: "POST",
    write: (kind, bounds) =>
      lensApi.invokeLens(
        issueKey,
        {
          on: target.address,
          kind: kind.id,
          ...(triggeredBy === undefined ? {} : { triggered_by: triggeredBy }),
        },
        bounds
      ),
  });

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  // A menu closes back onto its stored node, not onto the page body when its item disappears.
  const returnFocus = () => {
    const origin = wrapper.current?.closest<HTMLElement>(
      "[data-memo-surface], [data-node-row], [data-margin-item]"
    );
    if (origin?.hasAttribute("tabindex")) {
      origin.focus({ preventScroll: true });
    } else {
      trigger.current?.focus({ preventScroll: true });
    }
  };
  const returnFocusRef = useRef(returnFocus);
  returnFocusRef.current = returnFocus;

  useEffect(() => {
    if (!open || menuItemsOnly) return;
    const outside = (event: PointerEvent) => {
      if (!(event.target instanceof Node) || !wrapper.current?.contains(event.target)) {
        setOpen(false);
      }
    };
    const onEscape = (event: globalThis.KeyboardEvent) => {
      if (
        event.key !== "Escape" ||
        !(event.target instanceof Node) ||
        !wrapper.current?.contains(event.target)
      ) {
        return;
      }
      event.preventDefault();
      event.stopPropagation();
      returnFocusRef.current();
      setOpen(false);
    };
    document.addEventListener("pointerdown", outside);
    document.addEventListener("keydown", onEscape, true);
    return () => {
      document.removeEventListener("pointerdown", outside);
      document.removeEventListener("keydown", onEscape, true);
    };
  }, [menuItemsOnly, open]);

  useLayoutEffect(() => {
    if (
      open &&
      (menuItemsOnly || focusMenu.current || wrapper.current?.contains(document.activeElement))
    ) {
      const first = menu.current?.querySelector<HTMLElement>('[role="menuitem"]');
      first?.focus();
      if (first !== null && first !== undefined) focusMenu.current = false;
    }
  }, [open, catalogue.data, menuItemsOnly]);

  const pick = async (kind: LensKindRead) => {
    // The ref guards two presses before React commits the pending state.
    if (sending.current || state.phase === "lens-invoke/pending") return;
    sending.current = true;
    if (!menuItemsOnly) {
      returnFocus();
      setOpen(false);
    }
    dispatch({ type: "pick", kind });
    let invoked: LensInvoked | null;
    try {
      invoked = await write.mutateAsync(kind);
    } catch (error) {
      sending.current = false;
      if (mounted.current) dispatch({ type: "refused", error });
      return;
    }

    // Lens writes append no issue event. Refresh exactly once after this page's own write.
    // A failed refresh does not turn an accepted invocation into a refusal or an invented row.
    let refreshFailed = false;
    try {
      if (reread !== undefined) await reread(target.address);
      else {
        await client.fetchQuery({ ...nodeLensesQuery(target.address, lensApi), staleTime: 0 });
      }
    } catch {
      refreshFailed = true;
    }
    sending.current = false;
    const landing = lensLanding(view, placement, issueKey, invoked?.address);
    if (mounted.current) dispatch({ type: "succeeded", invoked, landing, refreshFailed });
    close?.();
    onLanded?.(landing, invoked);
  };

  const menuKeys = (event: KeyboardEvent<HTMLDivElement>) => {
    const entries = [...event.currentTarget.querySelectorAll<HTMLElement>("button")];
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      event.preventDefault();
      roveFocus(
        entries,
        event.target instanceof HTMLElement ? event.target : null,
        event.key === "ArrowDown" ? 1 : -1
      );
    } else if (event.key === "Home" || event.key === "End") {
      event.preventDefault();
      (event.key === "Home" ? entries[0] : entries.at(-1))?.focus();
    }
    // Enter and Space still activate native buttons; no tree shortcut sees a menu key.
    event.stopPropagation();
  };
  const pending = state.phase === "lens-invoke/pending";
  const catalogueItems =
    catalogueState.phase === "lens-catalogue/loading" ? (
      <p className={`px-2 py-2 text-sm ${pageMutedText}`} role="status" {...pageChrome}>
        {LENS_WORDS.catalogueLoading}
      </p>
    ) : catalogueState.phase === "lens-catalogue/failed" ? (
      <FailedReadLine
        message={`${LENS_WORDS.catalogueFailed} ${catalogueState.reason}`}
        onRetry={() => {
          focusMenu.current = true;
          void catalogue.refetch();
        }}
        retrying={catalogue.isFetching}
      />
    ) : catalogueState.kinds.length === 0 ? (
      <p className={`px-2 py-2 text-sm ${pageMutedText}`} {...pageChrome}>
        {LENS_WORDS.catalogueEmpty}
      </p>
    ) : (
      catalogueState.kinds.map((kind) => {
        const source = kind.sources?.[0];
        return (
          <button
            className={`${pageMenuItem} flex min-w-0 flex-col items-start gap-1`}
            disabled={pending}
            key={kind.id}
            onClick={() => {
              void pick(kind);
            }}
            role="menuitem"
            type="button"
          >
            <span className="whitespace-normal [overflow-wrap:anywhere]" {...authorText}>
              {kind.words}
            </span>
            {source === undefined ? null : (
              <span className={`text-xs ${pageMutedText}`} {...authorText}>
                {[source.standard, source.reference].filter(Boolean).join(" · ")}
              </span>
            )}
          </button>
        );
      })
    );
  return (
    <div
      className="relative inline-flex min-w-0 flex-wrap items-start gap-2"
      data-lens-control=""
      data-lens-invoke-state={state.phase}
      ref={wrapper}
    >
      {menuItemsOnly ? null : (
        <button
          aria-busy={pending || undefined}
          aria-expanded={open}
          aria-haspopup="menu"
          className={pageHeaderControl}
          disabled={pending}
          data-lens-trigger=""
          onClick={() => {
            if (sending.current) return;
            trigger.current?.focus({ preventScroll: true });
            focusMenu.current = !open;
            dispatch({ type: "dismiss" });
            setOpen((shown) => !shown);
          }}
          onMouseDown={(event) => event.preventDefault()}
          ref={trigger}
          tabIndex={tabStop ? 0 : -1}
          type="button"
          {...pageChrome}
        >
          {LENS_WORDS.act}
        </button>
      )}
      {menuItemsOnly ? (
        <div
          aria-busy={catalogue.isFetching || undefined}
          data-lens-catalogue-state={catalogueState.phase}
          ref={menu}
          role="group"
        >
          {catalogueItems}
        </div>
      ) : open ? (
        <div
          aria-busy={catalogue.isFetching || undefined}
          aria-label={LENS_WORDS.act}
          className={`${pageMenu} right-0 max-w-[calc(100vw-32px)]`}
          data-lens-catalogue-state={catalogueState.phase}
          onBlur={(event) => {
            const to = event.relatedTarget;
            if (to instanceof Node && !wrapper.current?.contains(to)) setOpen(false);
          }}
          onKeyDown={menuKeys}
          ref={menu}
          role="menu"
        >
          {catalogueItems}
        </div>
      ) : null}
      {pending ? (
        <span className={pageStatusProgressText} role="status" {...pageChrome}>
          {LENS_WORDS.examining}
        </span>
      ) : state.phase === "lens-invoke/refused" ? (
        <span
          className={pageFailedText}
          data-lens-refusal={state.refusal.kind}
          role="alert"
          {...pageChrome}
        >
          {state.refusal.sentence}
        </span>
      ) : state.phase === "lens-invoke/success" &&
        (state.landing.kind === "status" || state.refreshFailed) ? (
        <span role="status" {...pageChrome}>
          {state.refreshFailed ? LENS_WORDS.refreshFailed : LENS_WORDS.added}{" "}
          <Link
            className="underline underline-offset-2"
            to={lensGraphHref(issueKey, state.invoked?.address)}
          >
            {LENS_WORDS.openGraph}
          </Link>
        </span>
      ) : null}
    </div>
  );
}

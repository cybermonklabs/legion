import { type ReactNode, useEffect, useRef, useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { pillClassName } from "../../components/Pill";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { issueProject } from "../../lib/issue-key";
import {
  bgTransparent,
  focusWithinBorder,
  primaryButton,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  inputClasses,
  secondaryButtonCompact,
} from "../../theme/shell-classes";
import { useIssuePageChoice } from "../issue-page/choice";
import { routeProjectOf, unknownToShell } from "../refs/page-routes";
import { isPlainClick, opensInThisTab } from "../refs/picture-lightbox";
import { nodeRouteFromHref } from "../refs/routes";
import { issueOfPage, scopeOfPage } from "../search/bar-scope";
import { ConversationView } from "./ConversationView";
import type { GoingContextInput } from "./going-run";
import {
  asksPerson,
  clearPanelFocus,
  conversationTitle,
  conversationWorking,
  newConversation,
  newestRun,
  setClicked,
  setLevel,
  setPlace,
  setWide,
  shownState,
  useGoing,
  useSendQueued,
} from "./going-store";
import { useAsk } from "./useAsk";

interface WideInset {
  readonly left: string;
  readonly top: string;
}

/** A click outside the panel may name the issue or project for the next question. */
function clickedItem(target: EventTarget | null): GoingContextInput | undefined {
  if (!(target instanceof Element)) return undefined;
  const holder = target.closest("[data-dispatch-ref], a[href]");
  const reference = holder?.getAttribute("data-dispatch-ref") ?? holder?.getAttribute("href");
  if (reference === undefined || reference === null) return undefined;
  const route = nodeRouteFromHref(reference);
  if (route === undefined) return undefined;
  if ("key" in route) return { issue: route.key, project: issueProject(route.key) };
  return "project" in route ? { project: route.project } : undefined;
}

/** The docked conversation, which stays open when a link changes the page beside it. Only the
 *  conversation scrolls; widening keeps the same conversation, input and focus. */
export function SidePanel({ wideInset }: { readonly wideInset?: WideInset }): ReactNode {
  const going = useGoing();
  const { hash, pathname, search } = useLocation();
  const navigate = useNavigate();
  const [words, setWords] = useState("");
  const panelRef = useRef<HTMLElement>(null);
  const box = useRef<HTMLInputElement>(null);
  const side = going.place === "side";
  const wide = going.wide && wideInset !== undefined;
  const clicked = going.clicked?.path === pathname ? going.clicked.context : undefined;
  const outline = useIssuePageChoice()[0] === "outline";
  const context = {
    block: "",
    issue: issueOfPage(pathname, search, outline) ?? "",
    path: pathname,
    project: unknownToShell(pathname, outline) ? "" : (routeProjectOf(pathname) ?? ""),
    ...(clicked === undefined ? {} : { ...clicked, issue: clicked.issue ?? "" }),
  };
  const page = scopeOfPage(pathname, search, undefined, [], outline) ?? "this page";
  const chip = clicked?.issue || (clicked?.project ? `the project ${clicked.project}` : page);
  const asking = useAsk(context);
  useSendQueued((held) => side && asking.enter(held));

  useEffect(() => {
    if (!side || !going.panelFocus) return;
    box.current?.focus();
    clearPanelFocus();
  }, [going.panelFocus, side]);

  useEffect(() => {
    if (!side) return undefined;
    const click = (event: MouseEvent) => {
      if (
        !isPlainClick(event) ||
        !(event.target instanceof Node) ||
        panelRef.current?.contains(event.target)
      ) {
        return;
      }
      const item = clickedItem(event.target);
      if (item !== undefined) setClicked(item, pathname);
    };
    document.addEventListener("click", click, true);
    return () => document.removeEventListener("click", click, true);
  }, [pathname, side]);

  if (!side) return null;
  const open = going.conversation !== undefined || going.starting !== undefined;
  const newest = newestRun(going);
  const waiting = newest !== undefined && shownState(newest) === "waiting";
  const working = conversationWorking(going);
  let placeholder = open ? "Ask a follow-up…" : "Ask…";
  if (waiting) placeholder = "Waiting for approval";
  else if (asksPerson(going)) placeholder = "Answer…";
  const title = conversationTitle(going);
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: the panel delegates activation of its links and Escape from its controls; it is not itself a control.
    <aside
      aria-label="Command bar at the side"
      className={`fixed top-0 right-0 bottom-0 z-40 flex flex-col overflow-clip border-l shadow-2xl ${wide ? "w-auto" : "w-full sm:w-[420px]"} ${card} ${borderDefault}`}
      data-testid="going-side-panel"
      data-wide={String(wide)}
      id="going-side-panel"
      onClick={(event) => {
        // The table renderer and saved answer draw ordinary anchors. Follow recognized Dispatch
        // node routes here without reloading the app, including links in the full-table portal.
        if (event.defaultPrevented || !isPlainClick(event.nativeEvent)) return;
        const anchor = event.target instanceof Element ? event.target.closest("a[href]") : null;
        if (!(anchor instanceof HTMLAnchorElement) || !event.currentTarget.contains(anchor)) return;
        if (!opensInThisTab(anchor) || nodeRouteFromHref(anchor.href) === undefined) return;
        const path = `${anchor.pathname}${anchor.search}${anchor.hash}`;
        event.preventDefault();
        navigate(path, { replace: path === `${pathname}${search}${hash}` });
      }}
      onKeyDown={(event) => {
        if (event.key !== "Escape" || event.defaultPrevented) return;
        event.preventDefault();
        document.getElementById("main-content")?.focus();
      }}
      ref={panelRef}
      style={wide ? wideInset : undefined}
    >
      <div
        className={`flex shrink-0 items-center gap-2 border-b px-3 py-1.5 ${borderDefault}`}
        data-testid="going-header"
      >
        <h2
          className={`min-w-0 flex-1 truncate text-sm font-medium ${textPrimaryOnSurface}`}
          title={title}
        >
          {title || "Command bar"}
        </h2>
        {open ? (
          <button className={secondaryButtonCompact} onClick={newConversation} type="button">
            New
          </button>
        ) : null}
        <button
          aria-label="Open over the page"
          className={secondaryButtonCompact}
          onClick={() => setPlace("over")}
          title="Open over the page"
          type="button"
        >
          <svg aria-hidden="true" className="size-4" fill="none" viewBox="0 0 16 16">
            <rect
              height="11"
              rx="1.5"
              stroke="currentColor"
              strokeWidth="1.25"
              width="13"
              x="1.5"
              y="2.5"
            />
            <rect fill="currentColor" height="4" rx="0.75" width="7" x="4.5" y="5" />
          </svg>
        </button>
        {wideInset === undefined ? null : (
          <button className={secondaryButtonCompact} onClick={() => setWide(!wide)} type="button">
            {wide ? "Dock at the side" : "Widen the panel"}
          </button>
        )}
        <button
          aria-label="Close"
          className={secondaryButtonCompact}
          onClick={() => setPlace("closed")}
          title="Close"
          type="button"
        >
          <span aria-hidden="true">×</span>
        </button>
      </div>
      <div
        className={`mx-auto flex min-h-0 w-full flex-1 flex-col ${wide ? "max-w-3xl" : ""}`}
        data-testid="going-panel-column"
      >
        <ConversationView onContinue={asking.onContinue} onRetry={asking.retry} />
      </div>
      <div className={`shrink-0 border-t p-3 ${borderDefault}`}>
        <div className={`mx-auto w-full ${wide ? "max-w-3xl" : ""}`}>
          <div className="flex flex-wrap items-center gap-2">
            <select
              aria-label="Mode"
              className={secondaryButtonCompact}
              onChange={(event) => {
                const level = event.currentTarget.value;
                if (level === "fast" || level === "standard" || level === "deep") setLevel(level);
              }}
              value={going.level}
            >
              <option value="fast">Fast</option>
              <option value="standard">Standard</option>
              <option value="deep">Deep</option>
            </select>
            <div
              className={`flex min-w-48 flex-1 items-center gap-1.5 rounded-lg border px-1.5 ${inputClasses(true)} ${focusWithinBorder}`}
            >
              <span
                className={`${pillClassName("label")} max-w-48 min-w-0 shrink!`}
                data-testid="going-box-chip"
                title={chip}
              >
                <span className="min-w-0 truncate">{chip}</span>
              </span>
              <input
                aria-label="Ask the command bar"
                className={`block min-w-0 flex-1 px-1.5 py-2 text-sm outline-none ${bgTransparent}`}
                onChange={(event) => setWords(event.currentTarget.value)}
                onKeyDown={(event) => {
                  if (inputMethodKey(event)) {
                    // The Escape that cancels composition also belongs to the input method.
                    event.stopPropagation();
                    return;
                  }
                  if (event.key === "Enter" && !event.shiftKey && asking.enter(words)) {
                    event.preventDefault();
                    setWords("");
                  } else if (event.key === "Escape" && words === "" && working) {
                    event.preventDefault();
                    event.stopPropagation();
                    asking.escape(words);
                  }
                }}
                placeholder={placeholder}
                ref={box}
                style={{ minWidth: `calc(${placeholder.length}ch + 0.75rem)` }}
                type="text"
                value={words}
              />
            </div>
            {working ? (
              <button
                className={primaryButton}
                data-testid="going-stop"
                onClick={asking.stop}
                type="button"
              >
                Stop
              </button>
            ) : null}
          </div>
          {going.refusal === undefined ? null : (
            <p className={`mt-2 text-xs ${dangerText}`} role="alert">{going.refusal}</p>
          )}
        </div>
      </div>
    </aside>
  );
}

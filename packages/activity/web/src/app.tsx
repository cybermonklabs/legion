import { EmptyState } from "@legion/design/compositions";
import {
  Button,
  Dialog,
  DialogClose,
  DialogPopup,
  Popover,
  PopoverPopup,
  PopoverTrigger,
} from "@legion/design/ui";
import {
  type FormEvent,
  type MouseEvent,
  type RefObject,
  useCallback,
  useEffect,
  useRef,
  useState,
} from "react";
import {
  backdrop50,
  borderDefault,
  canvasText,
  kbdHint,
  railAccentText,
  railActiveBg,
  railBg,
  railBorder,
  railHoverBg,
  railHoverText,
  railMutedText,
  railSecondaryText,
  railText,
  secondaryButtonCompact,
  surfaceBg,
  textMutedOnSurface,
  textPrimaryOnCanvas,
} from "../../../dispatch/web/src/theme/shell-classes";
import {
  type Scope,
  type Selection,
  selectionFrom,
  selectionParams,
  type Window,
} from "../../shared/contract";
import {
  customWindowFormAttribute,
  customWindowInputs,
  customWindowOption,
  emptyShellClass,
  loadErrorClass,
  windowControlAttribute,
} from "../../shared/page-markers";
import { pageHref, readAddress, replaceParameters } from "./address";
import { watchActivityRevision } from "./api";
import { offeredWindows } from "./offered-windows";
import { browserSurfaceRegistry, type SurfaceRegistry } from "./routes";
import type { SurfaceProps } from "./surface";
import { AskDrawer, type AskRequest } from "./surfaces/ask/drawer";
import { WarmingNotice } from "./warming-notice";

function currentAddress(resolveSurface: SurfaceRegistry["resolveSurface"]) {
  const { pathname, search } = location;
  return readAddress(pathname, search, resolveSurface(pathname)?.queryParameters);
}

// The name of what the pages show, as the page header and the scope control both say it.
function scopeLabel(scope: Scope) {
  return scope.kind === "roots"
    ? scope.roots.join(" + ")
    : scope.kind === "project"
      ? `${scope.project} project`
      : scope.kind === "experiments"
        ? `Experiments: ${scope.ids.join(" + ")}`
        : "All projects";
}
function ScopePicker({
  scope,
  commit,
}: {
  scope: Scope;
  commit: (params: URLSearchParams) => void;
}) {
  const [open, setOpen] = useState(false);
  const [kind, setKind] = useState(scope.kind);
  const [value, setValue] = useState("");
  const [error, setError] = useState("");
  const label = scopeLabel(scope);

  function submit(event: FormEvent) {
    event.preventDefault();
    const params = new URLSearchParams();
    if (kind === "all") params.set("scope", "all");
    else if (kind === "project") params.set("project", value.trim().toUpperCase());
    else if (kind === "experiments") {
      for (const id of value.trim().split(/[\s,]+/)) params.append("experiment", id);
    } else {
      const [root, ...related] = value
        .trim()
        .toUpperCase()
        .split(/[\s,]+/);
      params.set("root", root ?? "");
      for (const key of related) params.append("related", key);
    }
    try {
      selectionFrom(params);
      commit(params);
      setOpen(false);
    } catch (cause) {
      setError((cause as Error).message);
    }
  }

  return (
    <Popover
      open={open}
      onOpenChange={(next) => {
        if (next) {
          setKind(scope.kind);
          setValue(
            scope.kind === "roots"
              ? scope.roots.join(", ")
              : scope.kind === "project"
                ? scope.project
                : scope.kind === "experiments"
                  ? scope.ids.join(", ")
                  : ""
          );
          setError("");
        }
        setOpen(next);
      }}
    >
      <PopoverTrigger aria-label={`Change scope: ${label}`} className={secondaryButtonCompact}>
        Change scope
      </PopoverTrigger>
      <PopoverPopup align="end" className="picker-popup">
        <form onSubmit={submit}>
          <label>
            Scope type
            <select
              value={kind}
              onChange={(event) => {
                setKind(event.target.value as Scope["kind"]);
                setValue("");
                setError("");
              }}
            >
              <option value="all">All projects</option>
              <option value="project">One project</option>
              <option value="roots">Issue trees</option>
              <option value="experiments">Experiments</option>
            </select>
          </label>
          {kind !== "all" && (
            <label>
              {kind === "project"
                ? "Project key"
                : kind === "experiments"
                  ? "Experiment IDs"
                  : "Root issue keys"}
              <input
                value={value}
                onChange={(event) => setValue(event.target.value)}
                autoComplete="off"
                placeholder={
                  kind === "project"
                    ? "CORE"
                    : kind === "experiments"
                      ? "trial-one, trial-two"
                      : "CORE-12, CORE-18"
                }
              />
            </label>
          )}
          {error && (
            <p className="form-error" role="alert">
              {error}
            </p>
          )}
          <Button type="submit" variant="primary">
            Apply scope
          </Button>
        </form>
      </PopoverPopup>
    </Popover>
  );
}

function WindowPicker({
  window,
  availableWindow,
  commit,
}: {
  window: Selection["window"];
  availableWindow?: Window;
  commit: (params: URLSearchParams) => void;
}) {
  const [open, setOpen] = useState(false);
  const [error, setError] = useState("");
  const exact = "from" in window ? window : availableWindow;
  const value = "hours" in window ? String(window.hours) : customWindowOption;
  function custom(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const data = new FormData(event.currentTarget);
    const from = Date.parse(`${data.get(customWindowInputs.from)}Z`);
    const to = Date.parse(`${data.get(customWindowInputs.to)}Z`);
    if (!(from < to)) {
      setError("Use a start time before the end time.");
      return;
    }
    commit(
      new URLSearchParams({ from: new Date(from).toISOString(), to: new Date(to).toISOString() })
    );
    setOpen(false);
  }

  return (
    <div className="flex flex-none items-center gap-1">
      <label
        className={`inline-flex min-h-11 items-center gap-2 rounded-lg border px-2 text-xs font-medium sm:min-h-7 ${borderDefault} ${surfaceBg}`}
      >
        <span className={textMutedOnSurface} aria-hidden="true">
          Window
        </span>
        <select
          aria-label="Window"
          {...{ [windowControlAttribute]: "" }}
          className="min-w-0 border-0 bg-transparent"
          value={value}
          onChange={(event) => {
            if (event.target.value === customWindowOption) setOpen(true);
            else commit(new URLSearchParams({ hours: event.target.value }));
          }}
        >
          {offeredWindows.map(({ hours, label }) => (
            <option key={hours} value={hours}>
              {label}
            </option>
          ))}
          <option value={customWindowOption}>Custom dates</option>
        </select>
      </label>
      {(value === customWindowOption || open) && (
        <Popover
          open={open}
          onOpenChange={(next) => {
            setError("");
            setOpen(next);
          }}
        >
          <PopoverTrigger aria-label="Edit custom dates" className={secondaryButtonCompact}>
            Edit
          </PopoverTrigger>
          <PopoverPopup align="end" className="picker-popup">
            <form {...{ [customWindowFormAttribute]: "" }} onSubmit={custom}>
              <label>
                Start (UTC)
                <input
                  type="datetime-local"
                  name={customWindowInputs.from}
                  step="0.001"
                  defaultValue={exact?.from.slice(0, -1)}
                  required
                />
              </label>
              <label>
                End (UTC)
                <input
                  type="datetime-local"
                  name={customWindowInputs.to}
                  step="0.001"
                  defaultValue={exact?.to.slice(0, -1)}
                  required
                />
              </label>
              {error && (
                <p className="form-error" role="alert">
                  {error}
                </p>
              )}
              <Button type="submit" variant="primary">
                Apply window
              </Button>
            </form>
          </PopoverPopup>
        </Popover>
      )}
    </div>
  );
}

const scopeKeys = ["scope", "project", "root", "related", "experiment"];
const windowKeys = ["hours", "from", "to"];

interface View {
  path: string;
  label: string;
  href: string;
  current: boolean;
}

function Navigation({
  home,
  views,
  follow,
  ask,
  closeRef,
}: {
  home: string;
  views: readonly View[];
  follow: (event: MouseEvent<HTMLAnchorElement>) => void;
  ask?: () => void;
  /** The drawer's Close button, which takes focus when the drawer opens; the rail has none. */
  closeRef?: RefObject<HTMLButtonElement | null>;
}) {
  const shortcut = /Mac|iPhone|iPad/.test(navigator.platform) ? "⌘K" : "Ctrl K";
  return (
    <>
      <div className="flex items-center justify-between">
        <a className="text-lg font-semibold" href={home} onClick={follow}>
          Activity
        </a>
        {closeRef && (
          <DialogClose
            ref={closeRef}
            render={<button type="button" />}
            aria-label="Close navigation"
            className={`rounded-lg px-3 py-2 text-sm font-medium ${railHoverBg}`}
          >
            Close
          </DialogClose>
        )}
      </div>
      <p className={`mt-1 text-sm ${railMutedText}`}>What the agents did, and what holds work</p>
      {ask && (
        <button
          type="button"
          aria-keyshortcuts="Control+K Meta+K"
          onClick={ask}
          className={`mt-4 flex min-h-11 w-full items-center justify-between rounded-lg px-3 text-left text-sm font-medium ${railSecondaryText} ${railHoverBg} ${railHoverText}`}
        >
          <span>Ask a question</span>
          <kbd className={`rounded px-1.5 py-0.5 text-xs font-medium ${kbdHint}`}>{shortcut}</kbd>
        </button>
      )}
      <nav aria-label="Activity views" className="mt-8 flex flex-col">
        {views.map((view) => (
          <a
            key={view.path}
            href={view.href}
            onClick={follow}
            aria-current={view.current ? "page" : undefined}
            className={`mt-1 flex min-w-0 items-baseline gap-2 rounded px-2 py-1.5 text-sm font-medium ${
              view.current
                ? `${railActiveBg} ${railAccentText}`
                : `${railSecondaryText} ${railHoverBg} ${railHoverText}`
            }`}
          >
            {view.label}
          </a>
        ))}
      </nav>
    </>
  );
}

const desktopQuery = "(min-width: 80rem)";

export function App({ registry = browserSurfaceRegistry() }: { registry?: SurfaceRegistry }) {
  const { resolveSurface, surfaces } = registry;
  const [address, setAddress] = useState(() => currentAddress(resolveSurface));
  const [windowRead, setWindowRead] = useState<Parameters<SurfaceProps["onWindowRead"]>[0]>();
  const [updated, setUpdated] = useState(false);
  const [navigationOpen, setNavigationOpen] = useState(false);
  // The selection that Ask opens on once the navigation drawer has closed (`handOverToAsk`).
  const askAfterNavigation = useRef<Selection>(undefined);
  const menuRef = useRef<HTMLButtonElement>(null);
  const closeRef = useRef<HTMLButtonElement>(null);
  const railRef = useRef<HTMLElement>(null);
  useEffect(() => watchActivityRevision(() => setUpdated(true)), []);
  const surface = resolveSurface(address.pathname);
  const View = surface?.Component;
  useEffect(() => {
    const restore = () => setAddress(currentAddress(resolveSurface));
    window.addEventListener("popstate", restore);
    return () => window.removeEventListener("popstate", restore);
  }, [resolveSurface]);
  useEffect(() => {
    document.title = surface ? `${surface.label} · Activity · Legion` : "Activity · Legion";
  }, [surface]);
  useEffect(() => {
    const wide = matchMedia(desktopQuery);
    const close = () => {
      if (wide.matches) setNavigationOpen(false);
    };
    wide.addEventListener("change", close);
    return () => wide.removeEventListener("change", close);
  }, []);

  const [asking, setAsking] = useState<{ request: AskRequest; open: boolean }>();
  const ask = useCallback((selection: Selection, question?: string) => {
    setAsking({ request: { selection, question }, open: true });
  }, []);
  // Ask from the navigation drawer closes the drawer first, as Dispatch's drawer does for Search,
  // and opens once the drawer has closed (`onOpenChangeComplete`), with focus on Menu: Ask then
  // gives focus back to Menu when it closes.
  const handOverToAsk = useCallback((selection: Selection) => {
    askAfterNavigation.current = selection;
    setNavigationOpen(false);
  }, []);

  function navigate(href: string) {
    if (href === `${location.pathname}${location.search}`) return;
    history.pushState(null, "", href);
    setAddress(currentAddress(resolveSurface));
  }

  function follow(event: MouseEvent<HTMLAnchorElement>) {
    if (event.button !== 0 || event.metaKey || event.altKey || event.ctrlKey || event.shiftKey)
      return;
    event.preventDefault();
    navigate(`${event.currentTarget.pathname}${event.currentTarget.search}`);
    window.scrollTo(0, 0);
  }

  function update(keys: readonly string[], values: URLSearchParams, reset?: readonly string[]) {
    navigate(`${address.pathname}?${replaceParameters(address.search, keys, values, reset)}`);
  }

  const selection = address.selection;
  const askOpen = asking?.open ?? false;
  useEffect(() => {
    if (!selection) return;
    const shortcut = (event: KeyboardEvent) => {
      if (event.key.toLowerCase() !== "k" || event.altKey || event.shiftKey) return;
      if (!event.metaKey && !event.ctrlKey) return;
      event.preventDefault();
      // Ask is modal, so the shortcut, like the header button, cannot replace its request. The
      // navigation drawer hands over to Ask, as its own Ask button does.
      if (navigationOpen) handOverToAsk(selection);
      else if (!askOpen) ask(selection);
    };
    window.addEventListener("keydown", shortcut);
    return () => window.removeEventListener("keydown", shortcut);
  }, [ask, askOpen, handOverToAsk, navigationOpen, selection]);

  function scopeReset(scope: Scope) {
    return selection && JSON.stringify(scope) !== JSON.stringify(selection.scope)
      ? surface?.queryParameters
          ?.filter((field) => field.resetOnScopeChange)
          .map(({ name }) => name)
      : undefined;
  }
  function hrefFor(path: string) {
    return pageHref(path, address, resolveSurface(path) === surface);
  }
  const views: View[] = surfaces.map((item) => ({
    path: item.path,
    label: item.label,
    href: hrefFor(item.path),
    current: surface === item,
  }));
  const askHere = selection ? () => ask(selection) : undefined;
  return (
    <div className={`min-h-dvh xl:flex ${canvasText}`}>
      <aside
        ref={railRef}
        aria-label="Activity"
        className={`hidden xl:sticky xl:top-0 xl:flex xl:h-dvh xl:w-80 xl:shrink-0 xl:flex-col xl:overflow-y-auto xl:border-r xl:p-5 ${railBorder} ${railBg} ${railText}`}
      >
        <Navigation home={hrefFor("/")} views={views} follow={follow} ask={askHere} />
      </aside>
      <div className="min-w-0 flex-1">
        <header
          className={`flex items-center justify-between border-b px-3 xl:hidden ${railBorder} ${railBg} ${railText}`}
        >
          <a className="shrink-0 text-lg font-semibold" href={hrefFor("/")} onClick={follow}>
            Activity
          </a>
          <button
            ref={menuRef}
            type="button"
            aria-expanded={navigationOpen}
            aria-label="Open navigation"
            className={`rounded-lg px-3 py-2 text-sm font-medium ${railHoverBg}`}
            onClick={() => setNavigationOpen(true)}
          >
            Menu
          </button>
        </header>
        <Dialog
          open={navigationOpen}
          onOpenChange={setNavigationOpen}
          onOpenChangeComplete={(open) => {
            const handedOver = askAfterNavigation.current;
            askAfterNavigation.current = undefined;
            if (open || !handedOver) return;
            // The Dialog gives focus back to Menu only after this call, so Ask would take the page
            // body as the control to return to.
            menuRef.current?.focus();
            ask(handedOver);
          }}
          restoreFocusTo={() => {
            if (!matchMedia(desktopQuery).matches) return menuRef.current;
            const rail = railRef.current;
            return (
              rail?.querySelector<HTMLAnchorElement>('a[aria-current="page"]') ??
              rail?.querySelector<HTMLAnchorElement>("a[href]")
            );
          }}
        >
          <DialogPopup
            placement="left"
            backdropClassName={backdrop50}
            surface="none"
            initialFocus={closeRef}
            aria-label="Navigation"
            className={`flex w-80 max-w-[calc(100vw-2rem)] flex-col overflow-y-auto border-b p-5 shadow-2xl ${railBorder} ${railBg} ${railText}`}
          >
            <Navigation
              home={hrefFor("/")}
              views={views}
              follow={(event) => {
                follow(event);
                setNavigationOpen(false);
              }}
              ask={selection ? () => handOverToAsk(selection) : undefined}
              closeRef={closeRef}
            />
          </DialogPopup>
        </Dialog>
        <div className="px-3.5 pt-3 pb-10 md:px-7 xl:pt-6">
          {selection && surface && (
            <header className={`mb-5 border-b pb-4 ${borderDefault}`}>
              <div className="flex flex-wrap items-center gap-2 md:min-h-12">
                <h1
                  className={`shrink-0 text-[22px] font-semibold tracking-tight ${textPrimaryOnCanvas}`}
                  tabIndex={-1}
                >
                  {surface.label}
                </h1>
                <div className="flex flex-wrap items-center gap-2 md:ml-auto">
                  <WindowPicker
                    window={selection.window}
                    availableWindow={
                      windowRead?.selection === selection ? windowRead.window : undefined
                    }
                    commit={(values) => update(windowKeys, values)}
                  />
                  <span className="xl:hidden">
                    <Button
                      variant="secondary-compact"
                      aria-keyshortcuts="Control+K Meta+K"
                      onClick={() => ask(selection)}
                    >
                      Ask
                    </Button>
                  </span>
                </div>
              </div>
              <div
                className={`mt-1 flex flex-wrap items-center gap-2 text-sm ${textMutedOnSurface}`}
              >
                <span className="min-w-0 wrap-anywhere">{scopeLabel(selection.scope)}</span>
                <ScopePicker
                  scope={selection.scope}
                  commit={(values) =>
                    update(scopeKeys, values, scopeReset(selectionFrom(values).scope))
                  }
                />
              </div>
            </header>
          )}
          <WarmingNotice />
          {updated && (
            <div className={loadErrorClass} role="status">
              <span>The app was updated. Reload the page.</span>
              <Button variant="secondary-compact" onClick={() => location.reload()}>
                Reload
              </Button>
            </div>
          )}
          {selection && View ? (
            <View
              selection={selection}
              setSelection={(next) =>
                update([...scopeKeys, ...windowKeys], selectionParams(next), scopeReset(next.scope))
              }
              onWindowRead={setWindowRead}
              queryParameters={address.queryParameters}
              setQueryParameters={(next) =>
                update(surface?.queryParameters?.map(({ name }) => name) ?? [], next)
              }
              ask={ask}
            />
          ) : (
            <main className={emptyShellClass}>
              <h1 className={`text-[22px] font-semibold tracking-tight ${textPrimaryOnCanvas}`}>
                {address.error ? "Invalid selection" : "Page not found"}
              </h1>
              <EmptyState
                label="Activity view unavailable"
                message={address.error ?? "This activity view is not registered."}
              />
              <a className="text-link" href="/" onClick={follow}>
                Open Activity
              </a>
            </main>
          )}
        </div>
      </div>
      {asking && (
        <AskDrawer
          request={asking.request}
          open={asking.open && !updated}
          onOpenChange={(open) => setAsking((current) => current && { ...current, open })}
        />
      )}
    </div>
  );
}

import { EmptyState } from "@legion/design/compositions";
import { Button, Popover, PopoverPopup, PopoverTrigger } from "@legion/design/ui";
import {
  type FormEvent,
  type MouseEvent,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import {
  borderDefault,
  canvasText,
  railActiveBg,
  railBg,
  railBorder,
  railHoverBg,
  railMutedText,
  railSecondaryText,
  railText,
  secondaryButtonCompact,
  surfaceBg,
  textMutedOnSurface,
  textPrimaryOnCanvas,
} from "../../../dispatch/web/src/theme/shell-classes";
import {
  experimentLabelKey,
  type Scope,
  type Selection,
  selectionFrom,
  selectionParams,
  type Window,
} from "../../shared/contract";
import { pageHref, readAddress, replaceParameters } from "./address";
import { watchActivityRevision } from "./api";
import { detailParameter, detailTarget } from "./detail/address";
import { type DetailOpening, pushedDetail, watchDetailOpen } from "./detail/open";
import { DetailView } from "./detail/view";
import { resolveSurface, surfaces } from "./routes";
import type { SurfaceProps } from "./surface";
import { AskDrawer, type AskRequest } from "./surfaces/ask/drawer";
import { ExperimentScopeChoice } from "./surfaces/experiment/scope-choice";
import { WarmingNotice } from "./warming-notice";

function currentAddress() {
  const { pathname, search } = location;
  return readAddress(pathname, search, resolveSurface(pathname)?.queryParameters);
}

function scopeLabel(scope: Scope): string {
  switch (scope.kind) {
    case "roots":
      return `${scope.roots.length === 1 ? "Issue tree" : "Issue trees"}: ${scope.roots.join(" + ")}`;
    case "project":
      return `Project: ${scope.project}`;
    case "experiments":
      return `${scope.ids.length === 1 ? "Experiment" : "Experiments"}: ${scope.ids.join(" + ")}`;
    case "label":
      return `Experiment: ${scope.label.replace(/^experiment:/, "")} (${scope.project})`;
    case "all":
      return "All projects";
  }
}

function ScopePicker({
  scope,
  window,
  commit,
}: {
  scope: Scope;
  window: Selection["window"];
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
          setKind(scope.kind === "label" ? "experiments" : scope.kind);
          setValue(
            scope.kind === "roots"
              ? scope.roots.join(", ")
              : scope.kind === "project"
                ? scope.project
                : scope.kind === "experiments"
                  ? scope.ids.join(", ")
                  : scope.kind === "label"
                    ? experimentLabelKey(scope.project, scope.label)
                    : ""
          );
          setError("");
        }
        setOpen(next);
      }}
    >
      <PopoverTrigger
        aria-label={`Change scope: ${label}`}
        title={label}
        className={`${secondaryButtonCompact} inline-flex max-w-full min-w-0 items-center gap-2 text-start`}
      >
        <span className={textMutedOnSurface} aria-hidden="true">
          Scope
        </span>
        <span className="line-clamp-2 wrap-anywhere whitespace-normal">{label}</span>
        <span
          className="size-2 shrink-0 -translate-y-0.5 rotate-45 border-r border-b"
          aria-hidden="true"
        />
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
                      ? "trial-one, or CORE/experiment:trial-one"
                      : "CORE-12, CORE-18"
                }
              />
            </label>
          )}
          {kind === "experiments" && (
            <ExperimentScopeChoice
              scope={scope}
              window={window}
              choose={(next) => {
                commit(
                  new URLSearchParams({ experiment: experimentLabelKey(next.project, next.label) })
                );
                setOpen(false);
              }}
            />
          )}
          {error && (
            <p className="form-error" role="alert">
              {error}
            </p>
          )}
          <div className="flex flex-wrap gap-2">
            <Button type="submit" variant="primary">
              Apply scope
            </Button>
            {scope.kind !== "all" && (
              <Button
                type="button"
                variant="secondary-compact"
                onClick={() => {
                  commit(new URLSearchParams({ scope: "all" }));
                  setOpen(false);
                }}
              >
                Reset to all projects
              </Button>
            )}
          </div>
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
  const value = "hours" in window ? String(window.hours) : "custom";
  function custom(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const data = new FormData(event.currentTarget);
    const from = Date.parse(`${data.get("from")}Z`);
    const to = Date.parse(`${data.get("to")}Z`);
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
          className="min-w-0 border-0 bg-transparent"
          value={value}
          onChange={(event) => {
            if (event.target.value === "custom") setOpen(true);
            else commit(new URLSearchParams({ hours: event.target.value }));
          }}
        >
          <option value="24">Last 24 hours</option>
          <option value="168">Last 7 days</option>
          <option value="custom">Custom dates</option>
        </select>
      </label>
      {(value === "custom" || open) && (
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
            <form onSubmit={custom}>
              <label>
                Start (UTC)
                <input
                  type="datetime-local"
                  name="from"
                  step="0.001"
                  defaultValue={exact?.from.slice(0, -1)}
                  required
                />
              </label>
              <label>
                End (UTC)
                <input
                  type="datetime-local"
                  name="to"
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

export function App() {
  const [address, setAddress] = useState(currentAddress);
  const [windowRead, setWindowRead] = useState<Parameters<SurfaceProps["onWindowRead"]>[0]>();
  const [updated, setUpdated] = useState(false);
  useEffect(() => watchActivityRevision(() => setUpdated(true)), []);
  const surface = resolveSurface(address.pathname);
  const View = surface?.Component;
  useEffect(() => {
    const restore = () => setAddress(currentAddress());
    window.addEventListener("popstate", restore);
    return () => window.removeEventListener("popstate", restore);
  }, []);
  const [opened, setOpened] = useState<{ opening: DetailOpening; scrollY: number }>();
  useEffect(
    () =>
      watchDetailOpen((opening) => {
        // A detail opened from a detail keeps the page's own opener and scroll for Back.
        setOpened((current) =>
          current && pushedDetail() > 1 ? current : { opening, scrollY: window.scrollY }
        );
        setAddress(currentAddress());
        window.scrollTo(0, 0);
      }),
    []
  );
  const detail = address.detail;
  const detailRef = detail === null ? null : detailTarget(detail);
  const detailName =
    detailRef &&
    [
      detailRef.group.kind === "issue" ? detailRef.group.key : detailRef.group.id,
      detailRef.kind === "group" ? "" : detailRef.role,
      detailRef.kind === "session" ? detailRef.session : "",
    ]
      .filter(Boolean)
      .join(" ");
  useEffect(() => {
    const page = surface ? `${surface.label} · Activity · Legion` : "Activity · Legion";
    document.title = detailName ? `${detailName} · ${page}` : page;
  }, [surface, detailName]);
  const pageHeading = useRef<HTMLHeadingElement>(null);
  const pageBody = useRef<HTMLDivElement>(null);
  const shownDetail = useRef(detail);
  useLayoutEffect(() => {
    const was = shownDetail.current;
    shownDetail.current = detail;
    if (was === null || detail !== null) return;
    window.scrollTo(0, opened?.scrollY ?? 0);
    const opener = opened?.opening.opener ?? null;
    const label = opener?.getAttribute("aria-label");
    let frame = 0;
    let frames = 0;
    const focusOpener = () => {
      const redrawn =
        label &&
        [...(pageBody.current?.querySelectorAll<HTMLElement>("[aria-label]") ?? [])].find(
          (element) => element.getAttribute("aria-label") === label
        );
      const target = opener?.isConnected ? opener : redrawn;
      if (target) target.focus({ preventScroll: true });
      else if (label && frames++ < 30) frame = requestAnimationFrame(focusOpener);
      else pageHeading.current?.focus({ preventScroll: true });
    };
    focusOpener();
    return () => cancelAnimationFrame(frame);
  }, [detail, opened]);
  function leaveDetail() {
    const depth = pushedDetail();
    if (depth > 0) {
      history.go(-depth);
      return;
    }
    const params = new URLSearchParams(address.search);
    params.delete(detailParameter);
    history.replaceState(null, "", `${address.pathname}?${params}`);
    setAddress(currentAddress());
  }

  const [asking, setAsking] = useState<{ request: AskRequest; open: boolean }>();
  const ask = useCallback((selection: Selection, question?: string) => {
    setAsking({ request: { selection, question }, open: true });
  }, []);

  function navigate(href: string) {
    if (href === `${location.pathname}${location.search}`) return;
    history.pushState(null, "", href);
    setAddress(currentAddress());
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
      // The open drawer is modal, so the shortcut, like the header button, cannot replace its request.
      if (!askOpen) ask(selection);
    };
    window.addEventListener("keydown", shortcut);
    return () => window.removeEventListener("keydown", shortcut);
  }, [ask, askOpen, selection]);

  function scopeReset(scope: Scope) {
    return selection && JSON.stringify(scope) !== JSON.stringify(selection.scope)
      ? [
          detailParameter,
          ...(surface?.queryParameters
            ?.filter((field) => field.resetOnScopeChange)
            .map(({ name }) => name) ?? []),
        ]
      : undefined;
  }
  function hrefFor(path: string) {
    return pageHref(path, address, resolveSurface(path) === surface);
  }
  const views = surfaces.map((item) => ({
    item,
    href: hrefFor(item.path),
    current: surface === item,
  }));
  return (
    <div className={`min-h-dvh xl:flex ${canvasText}`}>
      <aside
        aria-label="Activity"
        className={`hidden xl:sticky xl:top-0 xl:flex xl:h-dvh xl:w-72 xl:shrink-0 xl:flex-col xl:border-r xl:p-5 ${railBorder} ${railBg} ${railText}`}
      >
        <a className="text-lg font-semibold" href={hrefFor("/")} onClick={follow}>
          Activity
        </a>
        <p className={`mt-1 text-sm ${railMutedText}`}>What the agents did, and what holds work</p>
        <nav aria-label="Activity views" className="mt-6 flex flex-col gap-1">
          {views.map(({ item, href, current }) => (
            <a
              key={item.path}
              href={href}
              onClick={follow}
              aria-current={current ? "page" : undefined}
              className={`rounded-lg px-3 py-2 text-sm font-medium ${
                current ? railActiveBg : `${railSecondaryText} ${railHoverBg}`
              }`}
            >
              {item.label}
            </a>
          ))}
        </nav>
        {selection && (
          <button
            type="button"
            aria-keyshortcuts="Control+K Meta+K"
            onClick={() => ask(selection)}
            className={`mt-4 flex items-center justify-between rounded-lg px-3 py-2 text-sm font-medium ${railSecondaryText} ${railHoverBg}`}
          >
            Ask a question
            <kbd className={`text-xs ${railMutedText}`}>Ctrl K</kbd>
          </button>
        )}
      </aside>
      <div className="min-w-0 flex-1">
        <div
          className={`overflow-x-auto border-b px-2 py-2 xl:hidden ${railBorder} ${railBg} ${railText}`}
        >
          <nav aria-label="Activity views" className="flex gap-0.5">
            {views.map(({ item, href, current }) => (
              <a
                key={item.path}
                href={href}
                onClick={follow}
                aria-current={current ? "page" : undefined}
                className={`whitespace-nowrap rounded-lg px-2 py-1 text-sm font-medium ${
                  current ? railActiveBg : `${railSecondaryText} ${railHoverBg}`
                }`}
              >
                {item.label}
              </a>
            ))}
          </nav>
        </div>
        <div className="px-3.5 pt-3 pb-10 md:px-7 xl:pt-6">
          {selection && surface && (
            <header className={`mb-5 border-b pb-4 ${borderDefault}`}>
              <div className="flex flex-wrap items-center gap-2 md:min-h-12">
                <h1
                  className={`shrink-0 text-[22px] font-semibold tracking-tight ${textPrimaryOnCanvas}`}
                  ref={pageHeading}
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
              <div className="mt-1 flex items-center gap-2 max-[22rem]:flex-wrap">
                <div className="min-w-0">
                  <ScopePicker
                    scope={selection.scope}
                    window={selection.window}
                    commit={(values) =>
                      update(scopeKeys, values, scopeReset(selectionFrom(values).scope))
                    }
                  />
                </div>
                {"from" in selection.window && (
                  <p
                    className={`min-w-0 grow shrink-0 basis-40 wrap-anywhere text-xs leading-[14px] tabular-nums ${textMutedOnSurface}`}
                  >
                    <time dateTime={selection.window.from}>
                      {selection.window.from.replace("T", " ").replace(/(?:\.000)?Z$/, "")}
                    </time>{" "}
                    to{" "}
                    <time dateTime={selection.window.to}>
                      {selection.window.to.replace("T", " ").replace(/(?:\.000)?Z$/, "")}
                    </time>{" "}
                    UTC
                  </p>
                )}
              </div>
            </header>
          )}
          <WarmingNotice />
          {updated && (
            <div className="load-error" role="status">
              <span>The app was updated. Reload the page.</span>
              <Button variant="secondary-compact" onClick={() => location.reload()}>
                Reload
              </Button>
            </div>
          )}
          {selection && View ? (
            <>
              <div hidden={detail !== null} ref={pageBody}>
                <View
                  selection={selection}
                  setSelection={(next) =>
                    update(
                      [...scopeKeys, ...windowKeys],
                      selectionParams(next),
                      scopeReset(next.scope)
                    )
                  }
                  onWindowRead={setWindowRead}
                  queryParameters={address.queryParameters}
                  setQueryParameters={(next) =>
                    update(surface?.queryParameters?.map(({ name }) => name) ?? [], next)
                  }
                  ask={ask}
                />
              </div>
              {detail !== null && (
                <DetailView
                  key={detail}
                  value={detail}
                  selection={selection}
                  backLabel={`Back to ${surface?.label ?? "Activity"}`}
                  back={leaveDetail}
                />
              )}
            </>
          ) : (
            <main className="shell-empty">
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
          onNavigate={(href) => {
            setAsking((current) => current && { ...current, open: false });
            navigate(href);
            window.scrollTo(0, 0);
          }}
        />
      )}
    </div>
  );
}

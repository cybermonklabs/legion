import { EmptyState } from "@legion/design/compositions";
import { Button, Popover, PopoverPopup, PopoverTrigger } from "@legion/design/ui";
import { type FormEvent, type MouseEvent, useCallback, useEffect, useState } from "react";
import {
  type Scope,
  type Selection,
  selectionFrom,
  selectionParams,
  type Window,
} from "../../shared/contract";
import { pageHref, readAddress, replaceParameters } from "./address";
import { watchActivityRevision } from "./api";
import { resolveSurface, surfaces } from "./routes";
import type { SurfaceProps } from "./surface";
import { AskDrawer, type AskRequest } from "./surfaces/ask/drawer";
import { WarmingNotice } from "./warming-notice";

function currentAddress() {
  const { pathname, search } = location;
  return readAddress(pathname, search, resolveSurface(pathname)?.queryParameters);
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
  const label =
    scope.kind === "roots"
      ? scope.roots.join(" + ")
      : scope.kind === "project"
        ? `${scope.project} project`
        : scope.kind === "experiments"
          ? scope.ids.join(" + ")
          : "All projects";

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
      <PopoverTrigger aria-label={`Scope: ${label}`} className="control scope-trigger">
        <span className="control-tag">Scope</span> <span className="truncate">{label}</span>{" "}
        <span aria-hidden="true">⌄</span>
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
    <div className="window-picker">
      <label className="control">
        <span className="control-tag" aria-hidden="true">
          Window
        </span>
        <select
          aria-label="Window"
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
          <PopoverTrigger aria-label="Edit custom dates" className="control edit-window">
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
  useEffect(() => {
    document.title = surface ? `${surface.label} · Activity · Legion` : "Activity · Legion";
  }, [surface]);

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
      ? surface?.queryParameters
          ?.filter((field) => field.resetOnScopeChange)
          .map(({ name }) => name)
      : undefined;
  }
  function hrefFor(path: string) {
    return pageHref(path, address, resolveSurface(path) === surface);
  }
  return (
    <>
      <header className="shell">
        <a className="brand" href={hrefFor("/")} onClick={follow}>
          <svg className="brand-mark" viewBox="0 0 24 24" aria-hidden="true">
            <path d="M5 17V7h3v7h4v3zm8 0V7h6v3h-3v4h3v3z" fill="currentColor" />
          </svg>
          <span>
            Legion <strong>Activity</strong>
          </span>
        </a>
        <nav className="surface-nav" aria-label="Activity views">
          {surfaces.map((item) => (
            <a
              key={item.path}
              href={hrefFor(item.path)}
              onClick={follow}
              aria-current={surface === item ? "page" : undefined}
            >
              {item.label}
            </a>
          ))}
        </nav>
        {selection && (
          <div className="shell-controls">
            <ScopePicker
              scope={selection.scope}
              commit={(values) =>
                update(scopeKeys, values, scopeReset(selectionFrom(values).scope))
              }
            />
            <WindowPicker
              window={selection.window}
              availableWindow={windowRead?.selection === selection ? windowRead.window : undefined}
              commit={(values) => update(windowKeys, values)}
            />
            <Button aria-keyshortcuts="Control+K Meta+K" onClick={() => ask(selection)}>
              Ask
            </Button>
          </div>
        )}
      </header>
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
        <main className="shell-empty">
          <h1>{address.error ? "Invalid selection" : "Page not found"}</h1>
          <EmptyState
            label="Activity view unavailable"
            message={address.error ?? "This activity view is not registered."}
          />
          <a className="text-link" href="/" onClick={follow}>
            Open Activity
          </a>
        </main>
      )}
      {asking && (
        <AskDrawer
          request={asking.request}
          open={asking.open && !updated}
          onOpenChange={(open) => setAsking((current) => current && { ...current, open })}
        />
      )}
    </>
  );
}

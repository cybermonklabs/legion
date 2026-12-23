import { EmptyState } from "@legion/design/compositions";
import { Button, Popover, PopoverPopup, PopoverTrigger } from "@legion/design/ui";
import { type FormEvent, type MouseEvent, useEffect, useState } from "react";
import { type Scope, type Selection, selectionFrom, selectionParams } from "../../shared/contract";
import { resolveSurface, surfaces } from "./routes";

interface Address {
  pathname: string;
  search: string;
  selection: Selection | null;
  error: string | null;
}

function readAddress(now?: number): Address {
  const { pathname, search } = location;
  try {
    return {
      pathname,
      search,
      selection: selectionFrom(new URLSearchParams(search), now),
      error: null,
    };
  } catch (error) {
    return { pathname, search, selection: null, error: (error as Error).message };
  }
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
        : "All projects";

  function submit(event: FormEvent) {
    event.preventDefault();
    const params = new URLSearchParams();
    if (kind === "all") params.set("scope", "all");
    else if (kind === "project") params.set("project", value.trim().toUpperCase());
    else {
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
            </select>
          </label>
          {kind !== "all" && (
            <label>
              {kind === "project" ? "Project key" : "Root issue keys"}
              <input
                value={value}
                onChange={(event) => setValue(event.target.value)}
                autoComplete="off"
                placeholder={kind === "project" ? "CORE" : "CORE-12, CORE-18"}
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
  address,
  commit,
}: {
  address: Address & { selection: Selection };
  commit: (params: URLSearchParams) => void;
}) {
  const [open, setOpen] = useState(false);
  const [error, setError] = useState("");
  const params = new URLSearchParams(address.search);
  const value = params.has("from") ? "custom" : (params.get("hours") ?? "24");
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
                  defaultValue={address.selection.window.from.slice(0, -1)}
                  required
                />
              </label>
              <label>
                End (UTC)
                <input
                  type="datetime-local"
                  name="to"
                  step="0.001"
                  defaultValue={address.selection.window.to.slice(0, -1)}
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

const scopeKeys = ["scope", "project", "root", "related"];
const windowKeys = ["hours", "from", "to"];

export function App() {
  const [initialNow] = useState(() => Date.now());
  const [address, setAddress] = useState(() => readAddress(initialNow));
  const surface = resolveSurface(address.pathname);
  const View = surface?.Component;
  useEffect(() => {
    const restore = () =>
      setAddress(
        readAddress(
          typeof history.state?.activityNow === "number" ? history.state.activityNow : undefined
        )
      );
    history.replaceState({ ...history.state, activityNow: initialNow }, "");
    window.addEventListener("popstate", restore);
    return () => window.removeEventListener("popstate", restore);
  }, [initialNow]);
  useEffect(() => {
    document.title = surface ? `${surface.label} · Activity · Legion` : "Activity · Legion";
  }, [surface]);

  function navigate(href: string, now = Date.now()) {
    if (href === `${location.pathname}${location.search}`) return;
    history.pushState({ activityNow: now }, "", href);
    setAddress(readAddress(now));
  }

  function follow(event: MouseEvent<HTMLAnchorElement>) {
    if (event.button !== 0 || event.metaKey || event.altKey || event.ctrlKey || event.shiftKey)
      return;
    event.preventDefault();
    navigate(
      `${event.currentTarget.pathname}${event.currentTarget.search}`,
      history.state?.activityNow
    );
    window.scrollTo(0, 0);
  }

  function update(keys: string[], values: URLSearchParams) {
    const params = new URLSearchParams(address.search);
    for (const key of keys) params.delete(key);
    for (const [key, value] of values) params.append(key, value);
    navigate(`${address.pathname}?${params}`);
  }

  const selection = address.selection;
  return (
    <>
      <header className="shell">
        <a className="brand" href={`/${address.search}`} onClick={follow}>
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
              href={`${item.path}${address.search}`}
              onClick={follow}
              aria-current={surface === item ? "page" : undefined}
            >
              {item.label}
            </a>
          ))}
        </nav>
        {selection && (
          <div className="shell-controls">
            <ScopePicker scope={selection.scope} commit={(values) => update(scopeKeys, values)} />
            <WindowPicker
              address={{ ...address, selection }}
              commit={(values) => update(windowKeys, values)}
            />
          </div>
        )}
      </header>
      {selection && View ? (
        <View
          selection={selection}
          setSelection={(next) => update([...scopeKeys, ...windowKeys], selectionParams(next))}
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
    </>
  );
}

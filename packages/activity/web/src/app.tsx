import { Button, Field, Input, Popover, PopoverPopup, PopoverTrigger } from "@legion/design/ui";
import { type FormEvent, Suspense, useEffect, useState } from "react";
import { defaultRelatedRoots, defaultRoot, issueKeyPattern } from "../../shared/types";
import { scopeParams, useTree } from "./lib/api";
import { defaultHours, recentWindow, TimeWindowContext } from "./lib/time-window";
import { type View, views } from "./routes";

const windowChoices = [
  [6, "Last 6 hours"],
  [24, "Last day"],
  [72, "Last 3 days"],
  [168, "Last week"],
] as const;

interface Address {
  view: View | undefined;
  rootKey: string;
  related: string[];
  hours: number;
}

function locationState(): Address {
  const url = new URL(window.location.href);
  const root = (url.searchParams.get("root") ?? defaultRoot).trim().toUpperCase();
  const rootKey = issueKeyPattern.test(root) ? root : defaultRoot;
  const related = url.searchParams.has("related")
    ? (url.searchParams.get("related") ?? "").split(",").filter(Boolean)
    : rootKey === defaultRoot
      ? defaultRelatedRoots
      : [];
  const hours = Number(url.searchParams.get("hours"));
  return {
    view: views.find((view) => `/${view.id}` === url.pathname) ?? views[0],
    rootKey,
    related,
    hours: windowChoices.find(([value]) => value === hours)?.[0] ?? defaultHours,
  };
}

function addressUrl(address: Address) {
  if (address.view?.standalone) return `/${address.view.id}`;
  const params = scopeParams(address.rootKey, address.related);
  params.set("hours", String(address.hours));
  return `/${address.view?.id ?? "timeline"}?${params}`;
}

function TreePicker({ address, select }: { address: Address; select: (keys: string[]) => void }) {
  const [open, setOpen] = useState(false);
  const [text, setText] = useState("");
  const [error, setError] = useState("");
  function submit(event: FormEvent) {
    event.preventDefault();
    const keys = [
      ...new Set(
        text
          .trim()
          .toUpperCase()
          .split(/[\s,]+/)
          .filter(Boolean)
      ),
    ];
    if (keys.length === 0 || keys.length > 8 || keys.some((key) => !issueKeyPattern.test(key))) {
      setError("Enter one to eight issue keys, such as VLX-5003.");
      return;
    }
    select(keys);
    setOpen(false);
  }
  return (
    <Popover
      open={open}
      onOpenChange={(next) => {
        if (next) {
          setText([address.rootKey, ...address.related].join(", "));
          setError("");
        }
        setOpen(next);
      }}
    >
      <PopoverTrigger
        render={
          <Button variant="secondary">{`${address.rootKey}${address.related.length ? " + more" : ""}`}</Button>
        }
        aria-label="Choose issue trees"
      />
      <PopoverPopup className="w-72 p-4">
        <form className="grid gap-3" onSubmit={submit}>
          <Field label="Issue roots" error={error || undefined}>
            <Input
              value={text}
              onChange={(event) => setText(event.target.value)}
              placeholder="VLX-5003, VLX-5011"
            />
          </Field>
          <Button type="submit">Apply</Button>
        </form>
      </PopoverPopup>
    </Popover>
  );
}

export function App() {
  const [address, setAddress] = useState(locationState);
  const [windowRange, setWindowRange] = useState(() => recentWindow(address.hours));
  const standalone = address.view?.standalone === true;
  const tree = useTree(address.rootKey, address.related, !standalone);
  useEffect(() => {
    function restore() {
      const next = locationState();
      setAddress(next);
      setWindowRange(recentWindow(next.hours));
    }
    window.addEventListener("popstate", restore);
    return () => window.removeEventListener("popstate", restore);
  }, []);

  function navigate(next: Address) {
    window.history.pushState(null, "", addressUrl(next));
    if (next.hours !== address.hours) setWindowRange(recentWindow(next.hours));
    setAddress(next);
  }
  const ScopedView = address.view?.standalone ? undefined : address.view?.Component;
  const StandaloneView = address.view?.standalone ? address.view.Component : undefined;
  return (
    <div className="flex h-dvh flex-col overflow-hidden">
      <header className="shrink-0 border-b border-border bg-surface">
        <div className="mx-auto flex max-w-screen-2xl flex-wrap items-center gap-x-6 gap-y-1 px-4 pt-2 sm:px-6 sm:pt-0">
          <span className="flex h-9 shrink-0 items-center gap-2 font-semibold tracking-tight sm:h-14">
            <span
              className="grid size-6 place-items-center rounded-md bg-accent text-xs text-white"
              aria-hidden="true"
            >
              ◒
            </span>
            Activity
          </span>
          <nav
            aria-label="Activity views"
            className="order-last flex w-full flex-wrap justify-between gap-x-1 sm:order-none sm:w-auto sm:justify-start sm:gap-5"
          >
            {views.map((view) => (
              <a
                key={view.id}
                href={addressUrl({ ...address, view })}
                aria-current={address.view?.id === view.id ? "page" : undefined}
                className="flex min-h-10 shrink-0 items-center border-b-2 border-transparent text-xs font-medium text-text-muted hover:text-text aria-[current=page]:border-accent aria-[current=page]:text-text sm:min-h-14 sm:text-sm"
                onClick={(event) => {
                  if (
                    event.button === 0 &&
                    !event.metaKey &&
                    !event.ctrlKey &&
                    !event.shiftKey &&
                    !event.altKey
                  ) {
                    event.preventDefault();
                    navigate({ ...address, view });
                  }
                }}
              >
                {view.label}
              </a>
            ))}
          </nav>
          {!standalone && (
            <div className="ml-auto flex items-center gap-2">
              <TreePicker
                address={address}
                select={([rootKey, ...related]) => {
                  if (rootKey) navigate({ ...address, rootKey, related });
                }}
              />
              {address.view?.standalone !== true && address.view?.clock !== false && (
                <select
                  aria-label="Time window"
                  value={address.hours}
                  className="min-h-9 rounded-md border border-border-strong bg-bg px-2 text-sm"
                  onChange={(event) =>
                    navigate({ ...address, hours: Number(event.currentTarget.value) })
                  }
                >
                  {windowChoices.map(([hours, label]) => (
                    <option key={hours} value={hours}>
                      {label}
                    </option>
                  ))}
                </select>
              )}
            </div>
          )}
        </div>
      </header>
      <main className="mx-auto flex min-h-0 w-full max-w-screen-2xl flex-1 flex-col px-4 pt-4 pb-3 sm:px-6 sm:pt-5">
        {!standalone && tree.isPending && (
          <p role="status" className="text-sm text-text-muted">
            Reading issue trees…
          </p>
        )}
        {!standalone && tree.error && (
          <div className="flex items-start gap-3">
            <p role="alert" className="pt-2 text-sm text-danger">
              {tree.error.message}
            </p>
            <Button
              variant="secondary"
              pending={tree.isFetching}
              onClick={() => void tree.refetch()}
            >
              Retry
            </Button>
          </div>
        )}
        <Suspense
          fallback={
            <p role="status" className="text-sm text-text-muted">
              Reading view…
            </p>
          }
        >
          {StandaloneView && <StandaloneView />}
          {tree.data && ScopedView && (
            <TimeWindowContext.Provider value={windowRange}>
              <ScopedView tree={tree.data} rootKey={address.rootKey} />
            </TimeWindowContext.Provider>
          )}
        </Suspense>
      </main>
    </div>
  );
}

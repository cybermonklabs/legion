import { Select, SelectItem, SelectPopup, SelectTrigger, SelectValue } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffectEvent, useLayoutEffect, useRef, useState } from "react";
import { ApiError, api, apiErrorMessage } from "../../api/client";
import {
  type ExplorerFile,
  type ExplorerRepository,
  projectExplorerArtifactsQuery,
} from "../../api/project-documents";
import { backgroundRead, readingAs } from "../../api/read-purpose";
import { EmptyState } from "../../components/EmptyState";
import { LoadingLine } from "../../components/LoadingLine";
import { QueryError } from "../../components/QueryError";
import {
  addressPath,
  addressWithParam,
  copyAddress,
  traversalsSoFar,
  useAddressNavigate,
  useHistoryEntry,
  useNavigationState,
  usePageAddress,
} from "../../lib/page-address";

async function readFile({ id, version }: ExplorerFile, signal: AbortSignal): Promise<ArrayBuffer> {
  const { blob } = await api.getArtifactVersionBytes(id, version, { cache: "no-store", signal });
  return blob.arrayBuffer();
}

function locationFields(state: unknown): Record<string, unknown> {
  return typeof state === "object" && state !== null ? (state as Record<string, unknown>) : {};
}

function isExplorerEntry(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

interface ExplorerFrameProps {
  bytes: ArrayBuffer;
  onSourceRefused: (error: ApiError) => void;
  source: ExplorerFile | undefined;
}

const frameReadyTimeoutMs = 10_000;

function ExplorerFrame(props: ExplorerFrameProps) {
  const [attempt, setAttempt] = useState(0);
  return (
    <ExplorerFrameAttempt
      {...props}
      key={attempt}
      onRetry={() => setAttempt((previous) => previous + 1)}
    />
  );
}

function ExplorerFrameAttempt({
  bytes,
  onSourceRefused,
  onRetry,
  source,
}: ExplorerFrameProps & { onRetry: () => void }) {
  const frame = useRef<HTMLIFrameElement>(null);
  const frameView = useRef<{ hash: string; entry: number } | undefined>(undefined);
  const [timedOut, setTimedOut] = useState(false);
  const { hash, pathname, search } = usePageAddress();
  const navigate = useAddressNavigate();
  const { key, navigationType, state } = useHistoryEntry();
  const savedEntry = locationFields(state).explorerEntry;
  const entry = isExplorerEntry(savedEntry) ? savedEntry : 0;
  const history = useRef({ generation: 0, key, traversals: traversalsSoFar() });
  const readContext = useEffectEvent(() => ({
    bytes,
    entry,
    hash,
    onSourceRefused,
    source,
  }));
  const saveView = useEffectEvent((nextHash: string, push: boolean, nextEntry: number) => {
    navigate(`${pathname}${search}${nextHash}`, {
      replace: !push,
      state: { ...locationFields(state), explorerEntry: nextEntry },
    });
  });

  useLayoutEffect(() => {
    const origin = window.location.origin;
    const request = new AbortController();
    let readingSource = false;
    const readyTimeout = window.setTimeout(() => setTimedOut(true), frameReadyTimeoutMs);
    async function sendSource(target: Window) {
      if (readingSource) return;
      const { source } = readContext();
      if (source === undefined) {
        target.postMessage(
          { v: 1, type: "explorer-source", error: "No source file is available." },
          origin
        );
        return;
      }
      readingSource = true;
      try {
        const contents = await readFile(source, request.signal);
        if (!request.signal.aborted) {
          target.postMessage({ v: 1, type: "explorer-source", bytes: contents }, origin, [
            contents,
          ]);
        }
      } catch (error) {
        if (request.signal.aborted) return;
        if (
          error instanceof ApiError &&
          (error.status === 403 || (error.status === 404 && error.code === "ARTIFACT_NOT_FOUND"))
        ) {
          readContext().onSourceRefused(error);
          return;
        }
        const message = apiErrorMessage(error, "Could not load the source file.");
        target.postMessage({ v: 1, type: "explorer-source", error: message }, origin);
      } finally {
        readingSource = false;
      }
    }

    function receive(event: MessageEvent<unknown>) {
      const target = frame.current?.contentWindow;
      if (target == null || event.origin !== origin || event.source !== target) return;
      const message = event.data;
      if (
        message === null ||
        typeof message !== "object" ||
        !("v" in message) ||
        message.v !== 1 ||
        !("type" in message)
      )
        return;
      if (message.type === "explorer-ready") {
        window.clearTimeout(readyTimeout);
        setTimedOut(false);
        const { bytes, entry, hash } = readContext();
        const contents = bytes.slice(0);
        frameView.current = { hash, entry };
        target.postMessage(
          {
            v: 1,
            type: "explorer-data",
            bytes: contents,
            entry,
            hash,
            generation: history.current.generation,
          },
          origin,
          [contents]
        );
      } else if (frameView.current !== undefined) {
        if (message.type === "explorer-need-source") {
          void sendSource(target);
        } else if (
          message.type === "explorer-view" &&
          "generation" in message &&
          message.generation === history.current.generation &&
          traversalsSoFar() === history.current.traversals &&
          "hash" in message &&
          typeof message.hash === "string" &&
          (message.hash === "" || message.hash.startsWith("#")) &&
          "push" in message &&
          typeof message.push === "boolean"
        ) {
          const reportedEntry = "entry" in message ? message.entry : undefined;
          if (reportedEntry !== undefined && !isExplorerEntry(reportedEntry)) return;
          const shown = frameView.current;
          const nextEntry = reportedEntry ?? shown.entry;
          if (message.hash === shown.hash && nextEntry === shown.entry) return;
          frameView.current = { hash: message.hash, entry: nextEntry };
          saveView(message.hash, message.push, nextEntry);
        }
      }
    }

    window.addEventListener("message", receive);
    return () => {
      window.clearTimeout(readyTimeout);
      window.removeEventListener("message", receive);
      request.abort();
    };
  }, []);

  useLayoutEffect(() => {
    const navigation = history.current;
    const traversals = traversalsSoFar();
    const traversed =
      traversals !== navigation.traversals || (navigationType === "POP" && key !== navigation.key);
    navigation.key = key;
    navigation.traversals = traversals;
    const shown = frameView.current;
    if (shown === undefined || (!traversed && shown.hash === hash && shown.entry === entry)) return;
    frameView.current = { hash, entry };
    navigation.generation += 1;
    frame.current?.contentWindow?.postMessage(
      { v: 1, type: "explorer-go", hash, entry, generation: navigation.generation },
      window.location.origin
    );
  });

  return (
    <>
      <iframe
        className="block min-h-0 w-full flex-1 border-0"
        ref={frame}
        src="/explorer.html"
        title="Stack explorer"
      />
      {timedOut ? (
        <QueryError message="The stack explorer did not respond." onRetry={onRetry} />
      ) : null}
    </>
  );
}

function ExplorerRepositoryFrame({
  project,
  repository,
}: {
  project: string;
  repository: ExplorerRepository;
}) {
  const { data, source } = repository;
  const [opened] = useState(data);
  const [refused, setRefused] = useState<{ error: ApiError; source: ExplorerFile | undefined }>();
  const sourceRefusal =
    refused &&
    (refused.error.status === 403 ||
      (refused.source?.id === source?.id && refused.source?.version === source?.version))
      ? refused.error
      : undefined;
  const queryClient = useQueryClient();
  const queryKey = ["project", project, "explorer-bytes", data.id, data.version] as const;
  const updated = data.id !== opened.id || data.version !== opened.version;
  const file = useQuery({
    queryKey,
    enabled: sourceRefusal === undefined,
    queryFn: ({ signal }) =>
      updated ? readingAs(backgroundRead(), () => readFile(data, signal)) : readFile(data, signal),
    staleTime: Number.POSITIVE_INFINITY,
    gcTime: 0,
  });
  const error = sourceRefusal ?? file.error;
  if (error !== null) {
    return (
      <QueryError
        error={error}
        message={apiErrorMessage(error, "Could not load this project's architecture file.")}
        onRetry={() => {
          if (sourceRefusal !== undefined) setRefused(undefined);
          else return file.refetch();
        }}
        retrying={file.isFetching}
      />
    );
  }
  if (file.data === undefined) return <LoadingLine>Loading architecture…</LoadingLine>;
  return (
    <ExplorerFrame
      bytes={file.data}
      key={`${data.id}:${data.version}:${source?.id ?? ""}:${source?.version ?? ""}`}
      onSourceRefused={(refusal) => {
        setRefused({ error: refusal, source });
        queryClient.removeQueries({ queryKey, exact: true });
        if (refusal.status === 404) {
          void queryClient.invalidateQueries({
            queryKey: projectExplorerArtifactsQuery(project).queryKey,
          });
        }
      }}
      source={source}
    />
  );
}

export function ExplorerTab({
  project,
  repositories,
}: {
  project: string;
  repositories: readonly ExplorerRepository[];
}): ReactNode {
  const { hash, pathname, search } = usePageAddress();
  const navigate = useAddressNavigate();
  const state = useNavigationState();
  const params = copyAddress(search);
  const requested = params.get("repo");
  const selected =
    requested === null ? repositories[0] : repositories.find(({ slug }) => slug === requested);
  const defaultSlug = requested === null ? selected?.slug : undefined;
  useLayoutEffect(() => {
    if (defaultSlug !== undefined) {
      navigate(addressWithParam({ hash, pathname, search }, "repo", defaultSlug), { state });
    }
  }, [defaultSlug, hash, navigate, pathname, search, state]);
  return (
    <>
      {repositories.length === 0 || (repositories.length === 1 && selected !== undefined) ? null : (
        <div className="mb-2 flex min-w-0 items-center">
          <Select<string>
            items={Object.fromEntries(repositories.map(({ slug, label }) => [slug, label]))}
            onValueChange={(slug) => {
              if (slug === null || slug === selected?.slug) return;
              params.set("repo", slug);
              navigate(addressPath(pathname, params), {
                replace: false,
                state: { ...locationFields(state), explorerEntry: 0 },
              });
            }}
            value={selected?.slug ?? null}
          >
            <SelectTrigger aria-label="Repository" sizing="content">
              <SelectValue placeholder="Select a repository" />
            </SelectTrigger>
            <SelectPopup align="start" aria-label="Repository">
              {repositories.map(({ slug, label }) => (
                <SelectItem key={slug} value={slug}>
                  {label}
                </SelectItem>
              ))}
            </SelectPopup>
          </Select>
        </div>
      )}
      {selected === undefined ? (
        <EmptyState
          label="Architecture"
          message="This repository's architecture file is no longer available."
        />
      ) : (
        <ExplorerRepositoryFrame key={selected.slug} project={project} repository={selected} />
      )}
    </>
  );
}

import { Button, Dialog, DialogClose, DialogPopup, DialogTitle } from "@legion/design/ui";
import { useInfiniteQuery } from "@tanstack/react-query";
import type { TimelineSession, TranscriptPage } from "../../../../shared/timeline";
import type { TimeWindow } from "../../../../shared/types";
import { api } from "../../lib/api";
import { AskAbout, ExternalRecordLink, RecordLink } from "../../lib/view-ui";
import { markerColor, type Selection } from "./canvas";

const clock = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  hourCycle: "h23",
  timeZone: "UTC",
});

function Transcript({
  session,
  window,
}: {
  session: Pick<TimelineSession, "id"> & { host?: string };
  window: TimeWindow;
}) {
  const result = useInfiniteQuery({
    queryKey: ["transcript", session.host, session.id, window],
    initialPageParam: 0,
    getNextPageParam: (page: TranscriptPage) => page.next,
    queryFn: ({ pageParam, signal }) =>
      api<TranscriptPage>(
        `/api/timeline/transcript?${new URLSearchParams({ ...window, offset: String(pageParam), session: session.id, ...(session.host ? { host: session.host } : {}) })}`,
        { signal }
      ),
  });
  if (result.isPending)
    return (
      <p role="status" className="px-4 py-3 text-sm text-text-muted">
        Reading session…
      </p>
    );
  if (result.error)
    return (
      <p role="alert" className="px-4 py-3 text-sm text-danger">
        {result.error.message}
      </p>
    );
  const entries = result.data.pages.flatMap((page) => page.entries);
  return (
    <div className="min-h-0 overflow-auto">
      {entries.length === 0 && (
        <p className="px-4 py-3 text-sm text-text-muted">No transcript entries in this period.</p>
      )}
      <ol className="divide-y divide-border">
        {entries.map((entry) => (
          <li key={entry.id} className="grid gap-1.5 px-4 py-3">
            <div className="flex items-start justify-between gap-2 text-xs text-text-muted">
              <span className="min-w-0 overflow-hidden font-medium text-ellipsis capitalize">
                {entry.kind.replaceAll("_", " ")}
              </span>
              <a
                href={entry.link}
                className="shrink-0 hover:underline"
                target="_blank"
                rel="noreferrer"
              >
                {clock.format(entry.at)} UTC
              </a>
            </div>
            {entry.text && (
              <p className="text-sm wrap-anywhere whitespace-pre-wrap">{entry.text}</p>
            )}
          </li>
        ))}
      </ol>
      {result.hasNextPage && (
        <div className="px-4 py-3">
          <Button variant="secondary" onClick={() => void result.fetchNextPage()}>
            {result.isFetchingNextPage ? "Reading…" : "Read more"}
          </Button>
        </div>
      )}
    </div>
  );
}

export function TimelineDetails({
  selection,
  window,
  close,
}: {
  selection: Selection | null;
  window: TimeWindow;
  close: () => void;
}) {
  if (!selection) return null;
  const title = "session" in selection ? selection.session.label : selection.title;
  return (
    <Dialog
      open
      onOpenChange={(open) => {
        if (!open) close();
      }}
    >
      <DialogPopup placement="right" className="flex flex-col gap-0 p-0">
        <div className="shrink-0 border-b border-border px-4 py-3">
          <div className="flex items-start justify-between gap-2">
            <DialogTitle className="min-w-0 wrap-anywhere">{title}</DialogTitle>
            <DialogClose render={<Button variant="ghost">Close</Button>} />
          </div>
          {"session" in selection ? (
            <div className="mt-1 flex flex-wrap gap-x-3 text-xs text-text-muted">
              {selection.session.tie && (
                <>
                  <RecordLink issue={selection.session.tie.issueKey}>
                    {selection.session.tie.issueKey}
                  </RecordLink>
                  <span>{selection.session.tie.source}</span>
                </>
              )}
              <AskAbout
                session={{ ...selection.session, issue: selection.session.tie?.issueKey }}
              />
              {selection.session.link && <ExternalRecordLink href={selection.session.link} />}
            </div>
          ) : selection.issue ? (
            <div className="mt-1 flex items-center gap-2 text-xs">
              <AskAbout issue={selection.issue} />
              {selection.issueLink && <ExternalRecordLink href={selection.issueLink} />}
            </div>
          ) : null}
        </div>
        {"session" in selection ? (
          <Transcript session={selection.session} window={window} />
        ) : (
          <ol className="min-h-0 divide-y divide-border overflow-auto">
            {selection.markers.map((marker) => (
              <li key={marker.id} className="grid gap-2 px-4 py-3 text-sm">
                <div className="flex items-center gap-2">
                  <span
                    aria-hidden="true"
                    className="size-2 shrink-0 rotate-45 rounded-xs"
                    style={{ background: markerColor[marker.source] }}
                  />
                  <span className="font-medium capitalize">{marker.label}</span>
                  <span className="ml-auto shrink-0 text-xs text-text-muted">
                    {clock.format(marker.at)} UTC
                  </span>
                </div>
                {marker.detail && (
                  <p className="wrap-anywhere whitespace-pre-wrap text-text-muted">
                    {marker.detail}
                  </p>
                )}
                <div className="flex items-center gap-2">
                  <RecordLink issue={marker.issueKey} pull={marker.pull} external={marker.link} ask>
                    {marker.pull ? `#${marker.pull.number} · Rounds` : marker.issueKey}
                  </RecordLink>
                </div>
              </li>
            ))}
            {selection.markers.length === 0 && (
              <li className="px-4 py-3 text-sm text-text-muted">
                No recorded events in this period.
              </li>
            )}
          </ol>
        )}
      </DialogPopup>
    </Dialog>
  );
}

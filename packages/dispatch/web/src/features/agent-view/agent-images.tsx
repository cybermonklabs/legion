import type { AgentStreamImage } from "@legion/contracts";
import {
  isPictureType,
  PICTURE_SHOWN_MAX_BYTES,
  type PictureType,
} from "@legion/contracts/dispatch-text-rules";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useEffect, useRef } from "react";

import { isAgentHistoryNoAnswer } from "../../api/client";
import { readFailed, usePageRead } from "../../api/page-error";
import { backgroundRead, readingAs } from "../../api/read-purpose";
import { causedByReader, ownStopOf } from "../../components/focus-place";
import { QueryError } from "../../components/QueryError";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { useLastError } from "../../hooks/useLastError";
import { surfaceMutedBg, textMutedOnSurfaceMuted } from "../../theme/shell-classes";
import { formatArtifactBytes } from "../artifacts/file-words";
import type { PictureSession } from "./agent-images-part";
import { ImageFilename, ImageMark, ImagePreview, ImageRoot } from "./assistant-ui/image";
import { readAgentStreamImage } from "./stream-reads";

function ShownImage({
  image,
  name,
  session: { replays, reports, sessionId },
  type,
}: {
  image: AgentStreamImage;
  name: string;
  session: PictureSession;
  type: PictureType;
}): ReactNode {
  const queryKey = ["agent-stream-image", sessionId, image.cursor];
  const bytes = useQuery({
    queryFn: async ({ signal }) => {
      try {
        const address = await readAgentStreamImage(sessionId, image.cursor, type, signal);
        reports?.shown(name);
        return address;
      } catch (error) {
        if (isAgentHistoryNoAnswer(error)) reports?.refused(name);
        throw error;
      }
    },
    queryKey,
    staleTime: "static",
  });
  const read = usePageRead(queryKey, bytes);
  const unanswered = isAgentHistoryNoAnswer(useLastError(bytes.error));
  const refused = bytes.isError && unanswered;
  const canRetry = readFailed(bytes) && !unanswered;
  const { refetch } = bytes;
  const readAt = useRef(replays);
  useEffect(() => {
    if (!refused || readAt.current === replays) {
      readAt.current = replays;
      return;
    }
    readAt.current = replays;
    void readingAs(backgroundRead(), () => refetch());
  }, [refetch, refused, replays]);
  const frame = useRef<HTMLDivElement>(null);
  const againLeft = useFocusHandOff((left) => {
    const thread = frame.current?.closest<HTMLElement>("[data-live-thread]");
    return thread != null && causedByReader(left) ? ownStopOf(thread) : null;
  });
  const src = bytes.data;
  const format = type.slice("image/".length).toUpperCase();
  return (
    <ImageRoot ref={frame}>
      {src === undefined ? (
        <div className={`flex flex-col items-center justify-center gap-1 p-4 ${surfaceMutedBg}`}>
          <ImageMark crossed={refused || canRetry} />
          {canRetry ? (
            <QueryError
              alert={false}
              error={bytes.error}
              message="Could not load the image."
              onRetry={() => void bytes.refetch()}
              reads={[read]}
              retryLabel="Try again"
              retryRef={againLeft}
            />
          ) : refused ? (
            <p className={`text-sm ${textMutedOnSurfaceMuted}`}>This image cannot be shown.</p>
          ) : (
            <span className="sr-only">Loading the image…</span>
          )}
        </div>
      ) : (
        <ImagePreview
          alt={`${format} from the conversation, ${formatArtifactBytes(image.bytes)}`}
          src={src}
        />
      )}
    </ImageRoot>
  );
}

export function AgentImages({
  images,
  row,
  session,
}: {
  images: readonly AgentStreamImage[];
  row: string;
  session: PictureSession | undefined;
}): ReactNode {
  return images.map((image, index) => {
    const type = image.mimeType;
    return session === undefined ||
      !isPictureType(type) ||
      image.bytes > PICTURE_SHOWN_MAX_BYTES ? (
      <ImageRoot key={image.cursor}>
        <ImageFilename>
          {type} · {formatArtifactBytes(image.bytes)}
        </ImageFilename>
      </ImageRoot>
    ) : (
      <ShownImage
        image={image}
        key={image.cursor}
        name={`${row}#${index}`}
        session={session}
        type={type}
      />
    );
  });
}

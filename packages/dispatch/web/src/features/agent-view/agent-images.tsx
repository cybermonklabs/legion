import type { AgentStreamImage } from "@legion/contracts";
import {
  isPictureType,
  PICTURE_SHOWN_MAX_BYTES,
  type PictureType,
} from "@legion/contracts/dispatch-text-rules";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useEffect, useState } from "react";

import { QueryError } from "../../components/QueryError";
import { surfaceMutedBg } from "../../theme/shell-classes";
import { formatArtifactBytes } from "../artifacts/file-words";
import { ImageFilename, ImageMark, ImagePreview, ImageRoot } from "./assistant-ui/image";
import { readAgentStreamImage } from "./stream-reads";

function useObjectUrl(blob: Blob | undefined): string | undefined {
  const [made, setMade] = useState<{ blob: Blob; url: string }>();
  useEffect(() => {
    if (blob === undefined) return;
    const url = URL.createObjectURL(blob);
    setMade({ blob, url });
    return () => URL.revokeObjectURL(url);
  }, [blob]);
  return made !== undefined && made.blob === blob ? made.url : undefined;
}

function ShownImage({
  image,
  sessionId,
  type,
}: {
  image: AgentStreamImage;
  sessionId: string;
  type: PictureType;
}): ReactNode {
  const bytes = useQuery({
    queryFn: ({ signal }) => readAgentStreamImage(sessionId, image.cursor, type, signal),
    queryKey: ["agent-stream-image", sessionId, image.cursor],
    staleTime: Number.POSITIVE_INFINITY,
  });
  const src = useObjectUrl(bytes.data);
  const format = type.slice("image/".length).toUpperCase();
  return (
    <ImageRoot>
      {src === undefined ? (
        <div className={`flex flex-col items-center justify-center gap-1 p-4 ${surfaceMutedBg}`}>
          <ImageMark crossed={bytes.isError} />
          {bytes.isError ? (
            <QueryError
              alert={false}
              message="Could not load the image."
              onRetry={() => void bytes.refetch()}
              retryLabel="Try again"
              retrying={bytes.isFetching}
            />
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
  sessionId,
}: {
  images: readonly AgentStreamImage[];
  sessionId: string | undefined;
}): ReactNode {
  return images.map((image) => {
    const type = image.mimeType;
    return sessionId === undefined ||
      !isPictureType(type) ||
      image.bytes > PICTURE_SHOWN_MAX_BYTES ? (
      <ImageRoot key={image.cursor}>
        <ImageFilename>
          {type} · {formatArtifactBytes(image.bytes)}
        </ImageFilename>
      </ImageRoot>
    ) : (
      <ShownImage image={image} key={image.cursor} sessionId={sessionId} type={type} />
    );
  });
}

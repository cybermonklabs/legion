/*
 * The image element, copied from assistant-ui's `image.tsx` at commit
 * 0d24bdb7bbcc51bba387a05439c3c0d0af413cf3:
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/image.tsx
 * It draws an `AgentStreamImage`, whose bytes the session answers piece by piece on the history
 * request for the image's cursor, in place of a part's own `image` URL: while the pieces come it
 * draws the element's generating box, and an image past `AGENT_STREAM_IMAGE_SHOWN_MAX_BYTES`, or
 * of a type Dispatch does not draw for its own pictures (`isPictureType`), is drawn as its type
 * and size alone and never read. A message's images end with how many more its publisher left
 * out. The element's zoom overlay, actions, source and content-filter branches, which Dispatch
 * does not draw, are dropped; its marks are inline SVG and its classes Dispatch's theme tokens.
 *
 * Under assistant-ui's MIT License (its `LICENSE` file):
 *
 * MIT License
 *
 * Copyright (c) 2026 AgentbaseAI Inc.
 *
 * Permission is hereby granted, free of charge, to any person obtaining a copy
 * of this software and associated documentation files (the "Software"), to deal
 * in the Software without restriction, including without limitation the rights
 * to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
 * copies of the Software, and to permit persons to whom the Software is
 * furnished to do so, subject to the following conditions:
 *
 * The above copyright notice and this permission notice shall be included in all
 * copies or substantial portions of the Software.
 *
 * THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
 * IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
 * FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
 * AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
 * LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
 * OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
 * SOFTWARE.
 */

import type { DataMessagePartComponent } from "@assistant-ui/react";
import {
  AGENT_STREAM_IMAGE_SHOWN_MAX_BYTES,
  type AgentStreamImage,
} from "@legion/contracts/agent-stream-tools";
import { isPictureType, type PictureType } from "@legion/contracts/dispatch-text-rules";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useContext, useEffect, useRef, useState } from "react";

import { textMutedOnCanvas } from "../../../theme/classes";
import { borderDefault, dangerText, surfaceMutedBg } from "../../../theme/shell-classes";
import { formatArtifactBytes } from "../../artifacts/ArtifactHeader";
import type { AgentImagesData } from "../conversation";
import { readAgentStreamImage } from "../stream-reads";
import { AgentReadsContext } from "./agent-reads";
import { LeftOut } from "./left-out";

function ImageMark({ crossed = false }: { crossed?: boolean }): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className={`size-8 ${textMutedOnCanvas}`}
      fill="none"
      stroke="currentColor"
      strokeLinecap="round"
      strokeLinejoin="round"
      strokeWidth="1.5"
      viewBox="0 0 24 24"
    >
      <rect height="16" rx="2" width="18" x="3" y="4" />
      <circle cx="9" cy="10" r="2" />
      <path d="M21 16l-5-5-9 9" />
      {crossed ? <path d="M3 3l18 18" /> : null}
    </svg>
  );
}

function ImageRoot({ children }: { children: ReactNode }): ReactNode {
  return (
    <div
      className={`relative max-w-sm overflow-hidden rounded-lg border ${borderDefault}`}
      data-slot="image-root"
      data-testid="agent-image"
    >
      {children}
    </div>
  );
}

function ImagePreview({ alt, src }: { alt: string; src: string }): ReactNode {
  const imgRef = useRef<HTMLImageElement>(null);
  const [loadedSrc, setLoadedSrc] = useState<string | undefined>(undefined);
  const [errorSrc, setErrorSrc] = useState<string | undefined>(undefined);
  const loaded = loadedSrc === src;
  const error = errorSrc === src;

  useEffect(() => {
    const image = imgRef.current;
    if (!image?.complete) return;
    if (image.naturalWidth > 0) setLoadedSrc(src);
    else setErrorSrc(src);
  }, [src]);

  // The frame holds a box for the mark only until the picture loads; then it takes the picture's
  // own size, so a small picture leaves no empty band below it.
  return (
    <div className={`relative ${loaded ? "" : "min-h-11 min-w-11"}`} data-slot="image-preview">
      {!loaded && !error ? (
        <div
          className={`absolute inset-0 flex items-center justify-center ${surfaceMutedBg}`}
          data-slot="image-preview-loading"
        >
          <ImageMark />
        </div>
      ) : null}
      {error ? (
        <div
          className={`flex items-center justify-center p-4 ${surfaceMutedBg}`}
          data-slot="image-preview-error"
        >
          <ImageMark crossed />
        </div>
      ) : (
        <img
          alt={alt}
          className={`block h-auto w-full object-contain ${loaded ? "" : "invisible"}`}
          onError={() => setErrorSrc(src)}
          onLoad={() => setLoadedSrc(src)}
          ref={imgRef}
          src={src}
        />
      )}
    </div>
  );
}

function ImageGenerating({ failed }: { failed: boolean }): ReactNode {
  return (
    <div
      className={`flex flex-col items-center justify-center gap-1 p-4 ${surfaceMutedBg}`}
      data-slot="image-generating"
    >
      <ImageMark crossed={failed} />
      {failed ? (
        <span className={`text-xs ${dangerText}`}>Could not load the image.</span>
      ) : (
        <span className="sr-only">Loading the image…</span>
      )}
    </div>
  );
}

function ImageFilename({ children }: { children: ReactNode }): ReactNode {
  return (
    <span
      className={`block truncate px-2 py-1 text-xs ${textMutedOnCanvas}`}
      data-slot="image-filename"
    >
      {children}
    </span>
  );
}

/** An object URL for `blob` while the element that draws it is mounted, revoked after. */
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
    // A turn the thread's window stops drawing draws its image again from here when it comes back.
    queryKey: ["agent-stream-image", sessionId, image.cursor],
    retry: false,
    staleTime: Number.POSITIVE_INFINITY,
  });
  const src = useObjectUrl(bytes.data);
  const format = type.slice("image/".length).toUpperCase();
  return (
    <ImageRoot>
      {src === undefined ? (
        <ImageGenerating failed={bytes.isError} />
      ) : (
        <ImagePreview
          alt={`${format} from the conversation, ${formatArtifactBytes(image.bytes)}`}
          src={src}
        />
      )}
    </ImageRoot>
  );
}

export function AgentImage({ image }: { image: AgentStreamImage }): ReactNode {
  const sessionId = useContext(AgentReadsContext)?.sessionId;
  const type = image.mimeType;
  // The record names its own type, and a same-origin object URL of an SVG opens as a document of
  // Dispatch's origin, so only the types Dispatch draws for its own pictures are read.
  if (
    sessionId === undefined ||
    !isPictureType(type) ||
    image.bytes > AGENT_STREAM_IMAGE_SHOWN_MAX_BYTES
  ) {
    return (
      <ImageRoot>
        <ImageFilename>
          {type} · {formatArtifactBytes(image.bytes)}
        </ImageFilename>
      </ImageRoot>
    );
  }
  return <ShownImage image={image} sessionId={sessionId} type={type} />;
}

export function AgentImages({
  images,
  omitted,
}: {
  images: readonly AgentStreamImage[];
  omitted?: number | undefined;
}): ReactNode {
  return (
    <div className="mt-1 flex flex-wrap gap-2" data-slot="images">
      {images.map((image) => (
        <AgentImage image={image} key={image.cursor} />
      ))}
      <LeftOut className="w-full" count={omitted} item={["image", "images"]} />
    </div>
  );
}

/** A message's images, as the `agent-images` data part `toThreadMessages` makes of them. */
export const ImagesPart: DataMessagePartComponent<AgentImagesData> = ({ data }) => (
  <AgentImages images={data.images} omitted={data.omitted} />
);

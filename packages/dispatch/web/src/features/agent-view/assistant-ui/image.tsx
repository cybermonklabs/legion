/*
 * The image element, copied from assistant-ui's `image.tsx` at commit
 * 0d24bdb7bbcc51bba387a05439c3c0d0af413cf3:
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/image.tsx
 *
 * Under assistant-ui's MIT License (its `LICENSE` file, copied beside this one):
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

import { type ReactNode, type Ref, useEffect, useRef, useState } from "react";

import { textSecondaryOnSurfaceMuted } from "../../../theme/classes";
import {
  borderDefault,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
} from "../../../theme/shell-classes";

export function ImageMark({ crossed = false }: { crossed?: boolean }): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className={`size-8 ${textMutedOnSurfaceMuted}`}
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

export function ImageRoot({
  children,
  ref,
}: {
  children: ReactNode;
  ref?: Ref<HTMLDivElement>;
}): ReactNode {
  return (
    <div
      className={`relative max-w-sm overflow-hidden rounded-lg border ${borderDefault}`}
      data-slot="image-root"
      data-testid="agent-image"
      ref={ref}
    >
      {children}
    </div>
  );
}

export function ImagePreview({ alt, src }: { alt: string; src: string }): ReactNode {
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
          className={`flex flex-col items-center justify-center gap-1 p-4 ${surfaceMutedBg}`}
          data-slot="image-preview-error"
        >
          <ImageMark crossed />
          <span className={`text-xs ${textMutedOnSurfaceMuted}`}>Could not load the image.</span>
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

export function ImageFilename({ children }: { children: ReactNode }): ReactNode {
  return (
    <span
      className={`block truncate px-2 py-1 text-xs ${textSecondaryOnSurfaceMuted}`}
      data-slot="image-filename"
    >
      {children}
    </span>
  );
}

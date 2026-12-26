import { type ReactNode, useEffect, useRef, useState } from "react";
import type { Artifact, Version } from "../../api/types";
import { borderDefault } from "../../theme/shell-classes";
import { FileLine } from "./FileLine";
import { loading } from "./file-words";
import { artifactPageUrl } from "./version-address";

export function PageFrame({
  artifact,
  version,
}: {
  artifact: Artifact;
  version: Version;
}): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  const [loaded, setLoaded] = useState(false);
  const [fullscreen, setFullscreen] = useState(false);

  useEffect(() => {
    const changed = () => setFullscreen(document.fullscreenElement === box.current);
    const escape = (event: KeyboardEvent) => {
      if (event.key === "Escape" && document.fullscreenElement === box.current) {
        void document.exitFullscreen();
      }
    };
    document.addEventListener("fullscreenchange", changed);
    document.addEventListener("keydown", escape);
    return () => {
      document.removeEventListener("fullscreenchange", changed);
      document.removeEventListener("keydown", escape);
    };
  }, []);

  return (
    <div ref={box} className={fullscreen ? "flex h-dvh flex-col bg-canvas" : "space-y-2 bg-canvas"}>
      <div className="flex justify-end">
        <button
          aria-label="Full screen"
          className="inline-flex min-h-11 min-w-11 items-center justify-center"
          onClick={() => void box.current?.requestFullscreen()}
          type="button"
        >
          <svg
            aria-hidden="true"
            fill="none"
            height="16"
            stroke="currentColor"
            viewBox="0 0 16 16"
            width="16"
          >
            <path d="M2 6V2h4M10 2h4v4M14 10v4h-4M6 14H2v-4" />
          </svg>
        </button>
      </div>
      {!loaded ? <FileLine words={loading(artifact.name)} /> : null}
      <iframe
        className={`block w-full rounded-lg border ${borderDefault} ${fullscreen ? "min-h-0 flex-1" : "h-[80dvh] min-h-[480px]"}`}
        onLoad={() => setLoaded(true)}
        referrerPolicy="no-referrer"
        sandbox="allow-scripts"
        src={artifactPageUrl(artifact.id, version.number)}
        title={artifact.name}
      />
    </div>
  );
}

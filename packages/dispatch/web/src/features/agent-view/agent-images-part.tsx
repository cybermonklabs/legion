import type { DataMessagePartComponent } from "@assistant-ui/react";
import { createContext, lazy, type ReactNode, Suspense, useContext } from "react";

import { textMutedOnCanvas } from "../../theme/classes";
import type { AgentImagesData } from "./conversation";

export interface PictureReadReports {
  readonly refused: () => void;
  readonly shown: () => void;
}

export interface PictureSession {
  readonly sessionId: string;
  readonly replays: number;
  readonly reports?: PictureReadReports;
}

export const AgentImagesSession = createContext<PictureSession | undefined>(undefined);

const ShownImages = lazy(() =>
  import("./agent-images").then((module) => ({ default: module.AgentImages }))
);

export function AgentImagesBlock({ images, omitted }: AgentImagesData): ReactNode {
  const session = useContext(AgentImagesSession);
  return (
    <div className="mt-1 flex flex-wrap gap-2" data-slot="images">
      {images.length === 0 ? null : (
        <Suspense fallback={null}>
          <ShownImages images={images} session={session} />
        </Suspense>
      )}
      {omitted === undefined ? null : (
        <p className={`w-full text-xs ${textMutedOnCanvas}`}>
          {omitted} {omitted === 1 ? "image" : "images"} not shown
        </p>
      )}
    </div>
  );
}

export const AgentImagesPart: DataMessagePartComponent<AgentImagesData> = ({ data }) => (
  <AgentImagesBlock images={data.images} omitted={data.omitted} />
);

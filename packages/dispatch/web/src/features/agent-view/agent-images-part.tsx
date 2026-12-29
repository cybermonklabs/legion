import type { DataMessagePartComponent } from "@assistant-ui/react";
import { createContext, lazy, type ReactNode, Suspense, useContext } from "react";

import { textMutedOnCanvas } from "../../theme/classes";
import type { AgentImagesData } from "./conversation";

export const AgentImagesSession = createContext<string | undefined>(undefined);

const ShownImages = lazy(() =>
  import("./agent-images").then((module) => ({ default: module.AgentImages }))
);

export function AgentImagesBlock({ images, omitted }: AgentImagesData): ReactNode {
  const sessionId = useContext(AgentImagesSession);
  return (
    <div className="mt-1 flex flex-wrap gap-2" data-slot="images">
      {images.length === 0 ? null : (
        <Suspense fallback={null}>
          <ShownImages images={images} sessionId={sessionId} />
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

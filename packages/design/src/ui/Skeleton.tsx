import { usePaletteMark } from "./PaletteScope";

const HEIGHT = { words: "h-4", title: "h-7" } as const;

export interface SkeletonProps {
  readonly className?: string;
  readonly line?: keyof typeof HEIGHT;
}

export function Skeleton({ className, line = "words" }: SkeletonProps) {
  return (
    <div
      {...usePaletteMark()}
      aria-hidden="true"
      className={`animate-pulse rounded-md bg-surface-hover motion-reduce:animate-none ${HEIGHT[line]} ${className ?? ""}`}
    />
  );
}

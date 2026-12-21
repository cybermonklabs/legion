import { type ComponentProps, lazy, type ReactNode, Suspense } from "react";

// Most documents and Markdown bodies have no ask blocks. Leave their renderer out of the entry.
const BlockCard = lazy(() =>
  import("./AskBlockCard").then(({ AskBlockCard }) => ({ default: AskBlockCard }))
);
const TextCard = lazy(() =>
  import("./AskBlockCard").then(({ TextAskBlockCard }) => ({ default: TextAskBlockCard }))
);

export function AskBlockCard(props: ComponentProps<typeof BlockCard>): ReactNode {
  return (
    <Suspense fallback={null}>
      <BlockCard {...props} />
    </Suspense>
  );
}

export function TextAskBlockCard(props: ComponentProps<typeof TextCard>): ReactNode {
  return (
    <Suspense fallback={null}>
      <TextCard {...props} />
    </Suspense>
  );
}

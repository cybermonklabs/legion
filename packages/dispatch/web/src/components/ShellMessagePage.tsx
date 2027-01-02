import type { ReactNode } from "react";

import { canvasText, card, textMutedOnSurface } from "../theme/shell-classes";

export function ShellMessagePage({
  children,
  title,
}: {
  children?: ReactNode;
  title: string;
}): ReactNode {
  return (
    <main className={`grid min-h-dvh place-items-center px-6 ${canvasText}`}>
      <section className={`w-full max-w-md rounded-lg border p-8 ${card}`}>
        <p className={`text-xs font-medium ${textMutedOnSurface}`}>Dispatch</p>
        <h1 className="mt-2 text-xl font-semibold">{title}</h1>
        {children}
      </section>
    </main>
  );
}

import { ComposerPrimitive } from "@assistant-ui/react";
import type { ReactElement, ReactNode } from "react";

export function Faults({ active }: { active: boolean }) {
  return (
    <section>
      <button type="button">Native</button>
      <input aria-label="Editable" />
      <div role="menu" />
      <div popover="auto" />
      <div style={{ color: "#123456" }} />
      <div className="rounded-[13px]" />
      <div style={{ padding: active ? 13 : 17 }} />
      <div className={active ? "type-body" : "text-[17px]"} />
      <div className="p-5" />
      <input type="hidden" />
      <input aria-label="Attach file" type="file" />
      <ComposerPrimitive.Input render={<textarea aria-label="Composer" />} />
      {/* biome-ignore lint/plugin: Deliberate legacy control for this scratch proof. */}
      <button type="button">Suppressed</button>
      <button type="button">Still reported</button>
    </section>
  );
}

export interface FaultyProps {
  children?: ReactNode;
  extra?: ReactNode;
  render(): React.ReactElement;
  renderOption?: (value: string) => ReactElement;
  title: string;
}

import { ComposerPrimitive } from "@assistant-ui/react";
import { PopoverTrigger } from "@legion/design/ui";

export function ReviewClean({ host }: { host: HTMLElement }) {
  return (
    <section>
      <PopoverTrigger render={<button type="button" />} />
      <PopoverTrigger render={<button type="button">Open</button>}>
        Contents
      </PopoverTrigger>
      <ComposerPrimitive.Input render={<textarea aria-label="Composer" />} />
      <div style={{ padding: "0 1px 4px 8px" }} />
      <div style={{ margin: "auto -12px .75rem 0px" }} />
      <div style={{ padding: "0.0px -0 +16px 24px" }} />
      <div style={{ padding: "32px 1rem 1.5rem 2rem" }} />
      <div style={{ padding: "var(--space-inset) 8px" }} />
      <div style={{ padding: `${host.getBoundingClientRect().height}px 0` }} />
      <div style={{ padding: "calc(var(--space-inset) + 3px) 0", width: "13px 17px" }} />
      <div style={{ fontWeight: 400 }} />
      <div style={{ fontWeight: "500" }} />
      <div style={{ fontWeight: 600 }} />
      <div style={{ fontWeight: "normal" }} />
      <div style={{ fontWeight: "inherit" }} />
      <div style={{ fontWeight: "var(--weight-label)" }} />
      <div className="text-sm leading-prose px-4 hover:rounded-md z-(--layer-popup) bg-surface" />
    </section>
  );
}

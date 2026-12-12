import {
  createContext,
  type HTMLAttributes,
  type ReactNode,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { BODY_FRAME_CLASS, type BodyFrameLayout, bodyFrameLayout } from "./body-frame";
import { TextCommentComposerScope } from "./TextCommentComposer";

const FrameContext = createContext<BodyFrameLayout>(bodyFrameLayout(0));

/** The measured allocation is shared with portals, including inline threads and the memo. */
export function useBodyFrame(): BodyFrameLayout {
  return useContext(FrameContext);
}

export type BodyFrameProps = HTMLAttributes<HTMLDivElement>;

/** Mount once around the allocation that owns both Contents and the body views. It supplies
 * named container queries to descendants; it never shortens or remounts their text on resize. */
export function BodyFrame({
  children,
  className = "",
  style,
  ...props
}: BodyFrameProps): ReactNode {
  const frame = useRef<HTMLDivElement>(null);
  const [layout, setLayout] = useState(() => bodyFrameLayout(0));
  useLayoutEffect(() => {
    const element = frame.current;
    if (element === null) return;
    const measure = () => {
      const width = element.getBoundingClientRect().width;
      setLayout((held) => (held.width === width ? held : bodyFrameLayout(width)));
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return () => observer.disconnect();
  }, []);
  return (
    <div
      {...props}
      className={`${BODY_FRAME_CLASS} ${className}`}
      data-body-frame=""
      data-margin-placement={layout.margin}
      ref={frame}
      style={{ ...style, containerName: "issue-body-frame", containerType: "inline-size" }}
    >
      <FrameContext.Provider value={layout}>
        <TextCommentComposerScope>{children}</TextCommentComposerScope>
      </FrameContext.Provider>
    </div>
  );
}

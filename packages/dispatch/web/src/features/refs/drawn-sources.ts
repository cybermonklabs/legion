/** The authored DOM behind a drawing: a generated diagram's source, or the detached copy of a
 *  code block's authored words, kept when the block is coloured in place. */
export const drawnSources = new WeakMap<Node, HTMLElement>();

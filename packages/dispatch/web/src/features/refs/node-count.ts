export function nodeCount(node: Node, limit: number): number {
  let count = 1;
  for (let child = node.firstChild; child !== null && count < limit; child = child.nextSibling) {
    count += nodeCount(child, limit - count);
  }
  return count;
}

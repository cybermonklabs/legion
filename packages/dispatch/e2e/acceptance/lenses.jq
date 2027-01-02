def lens: .lens + {address, author, created_at, state, visibility};

.[-1].items[0] as $node
| {
    answers: .,
    on: ($node | {address, kind, visibility}),
    lens: ($node | if .lens == null then null else lens end),
    lenses: ([.[:-1][].items[] | lens] | reverse)
  }

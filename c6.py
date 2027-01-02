from carry import *
P, T, R = D + 'itemblocks/place.go', D + 'itemblocks/place_test.go', D + 'refs/item_blocks.go'
def checks(at):
    return {
     P: sub(show(at, P), [
      ('''// turn, since the first line that is no definition is most often the first one without. ok is false
// where the hashes are not those of body's blocks, or finding them takes more work than placeWork:
// in a text of up to about 170 lines each such line gets its try, and in a longer one not the last
// ones.
''', '''// turn, since the first line that is no definition is most often the first one without. The end of
// body is tried after them: a body of definitions alone has no block. ok is false where the hashes
// are not those of body's blocks, or finding them takes more work than placeWork. A try costs the
// size of body, and hashWork for each of its lines. So each start of a small text gets its try, and
// of a large one, in bytes or in lines, at least the first of each kind.
'''),
      ('tries := 3 + placeWork/', 'tries := 4 + placeWork/'),
      ('''		if !definition || ending < 0 {
			return starts
		}
''', '''		if !definition {
			return starts
		}
		if ending < 0 {
			return append(starts, len(body))
		}
'''),
     ]),
     T: sub(show(at, T), [
      ('''		{"nothing but a definition", "[1]: /u\\n", nil, nil},
''', '''		{"nothing but a definition", "[1]: /u\\n", nil, nil},
		{"nothing but a definition, on a line without an end", "[1]: /u", nil, nil},
		{"nothing but definitions under a mark", "\\ufeff\\n[1]: /u\\n[2]:\\n/v", nil, nil},
		{"each kind of start, in a long text", "\\ufeff\\n[1]: /u\\nSee [a][1]:\\n" + endless, []string{"See [a][1]:", endless}, nil},
'''),
      ('''	long := "| a |\\n|---|" + strings.Repeat("\\n| 1 |", 200)
''', '''	long := "| a |\\n|---|" + strings.Repeat("\\n| 1 |", 200)
	endless := "| a |\\n|---|" + strings.Repeat("\\n| 1 |", 2*placeWork/hashWork)
'''),
     ]),
     R: sub(show(at, R), [
      ('''	if indexedSum != itemblocks.BodySHA256(body) {
		return nil, title, false, true, nil
	}
	blocks, err = blocksAsIndexed(ctx, texts, body, stored)
	return blocks, title, true, true, err
}
''', '''	blocks, asIndexed, err = blocksAsIndexed(ctx, texts, body, itemblocks.BodySHA256(body), indexedSum, stored)
	return blocks, title, asIndexed, true, err
}
'''),
      ('''	if i.state.indexed && i.state.bodySHA256 == bodySum {
		return blocksAsIndexed(ctx, texts, body, i.stored)
	}
	return itemblocks.Split(ctx, texts, body)
}

func blocksAsIndexed(ctx context.Context, texts *doctext.Texts, body string, stored []itemblocks.Stored) ([]itemblocks.Block, error) {
	if blocks, ok := itemblocks.BlocksAsStored(body, stored); ok {
		return blocks, nil
	}
	return itemblocks.Split(ctx, texts, body)
}
''', '''	blocks, asIndexed, err := blocksAsIndexed(ctx, texts, body, bodySum, i.state.bodySHA256, i.stored)
	if asIndexed || err != nil {
		return blocks, err
	}
	return itemblocks.Split(ctx, texts, body)
}

func blocksAsIndexed(
	ctx context.Context, texts *doctext.Texts, body, bodySum, indexedSum string, stored []itemblocks.Stored,
) (blocks []itemblocks.Block, asIndexed bool, err error) {
	if indexedSum != bodySum {
		return nil, false, nil
	}
	if blocks, ok := itemblocks.BlocksAsStored(body, stored); ok {
		return blocks, true, nil
	}
	blocks, err = itemblocks.Split(ctx, texts, body)
	return blocks, true, err
}
'''),
     ])}
carry({'checks': (checks, 'dispatch: a text of definitions alone has the blocks it was stored with\n\nIts last line can lack an end, so the end of the text is a start too. A\nlong text gets the try of each kind of start under a mark. One function\ncompares the sum of the text and finds its blocks.')})

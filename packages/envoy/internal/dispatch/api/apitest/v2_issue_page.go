//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"os"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/issuelistseed"
)

var SeededCorpora = struct {
	sync.Mutex
	ByProfile map[issuelistseed.Profile]issuelistseed.Corpus
}{ByProfile: map[issuelistseed.Profile]issuelistseed.Corpus{}}

func IssueListCorpus(profile issuelistseed.Profile) storetest.Filled {
	return storetest.Filled{Key: "issuelistseed." + profile.String(), Fill: func(ctx context.Context, database *store.Store) error {
		corpus, err := issuelistseed.Seed(ctx, database.Pool, profile)
		if err != nil {
			return err
		}
		if corpus, err = issuelistseed.WriteBoard(ctx, database.Pool, corpus); err != nil {
			return err
		}
		for _, vacuum := range []string{`vacuum (analyze)`, `vacuum issues`} {
			if _, err := database.Pool.Exec(ctx, vacuum); err != nil {
				return fmt.Errorf("%s the template of %s: %w", vacuum, profile, err)
			}
		}
		SeededCorpora.Lock()
		defer SeededCorpora.Unlock()
		SeededCorpora.ByProfile[profile] = corpus
		return nil
	}}
}

func EagerIssueListCorpora() ([]storetest.Filled, []storetest.From, error) {
	switch corpora := os.Getenv("DISPATCH_API_ISSUE_LIST_CORPORA"); corpora {
	case "":
		return nil, nil, nil
	case "access-tree":
		return []storetest.Filled{IssueListCorpus(issuelistseed.AccessTree)}, nil, nil
	case "production":
		return []storetest.Filled{IssueListCorpus(issuelistseed.Production)}, nil, nil
	case "scale":
		scales, err := IssueListScales()
		if err != nil {
			return nil, nil, err
		}
		return nil, []storetest.From{ScaleCorpus(scales[0]), ScaleCorpus(scales[1])}, nil
	default:
		return nil, nil, fmt.Errorf("DISPATCH_API_ISSUE_LIST_CORPORA=%q names no corpus: want access-tree, production or scale", corpora)
	}
}

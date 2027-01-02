package core

import (
	"context"

	"errors"

	"time"

	"github.com/jackc/pgx/v5"
)

const (
	searchTextParam    = 1
	searchTermParam    = 4
	SearchVectorParam  = 9
	SearchOwnKeysParam = 12

	SearchBesideWait = 10 * time.Millisecond
)

var SearchTypedParams = []int{searchTextParam, searchTermParam, SearchOwnKeysParam}

var ErrNoSearchVector = errors.New("no vector came for the search's text")

type (
	SearchVector func(context.Context) ([]float32, error)
	SharedRead   func(ctx context.Context, tx pgx.Tx, vector SearchVector) error
)

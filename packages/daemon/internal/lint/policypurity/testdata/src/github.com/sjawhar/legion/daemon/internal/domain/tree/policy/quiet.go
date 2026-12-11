package policy

import (
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/domain/mirror/policy"
	"github.com/sjawhar/legion/daemon/internal/domain/repos/policy"
	"github.com/sjawhar/legion/daemon/internal/kernel/value"
)

var _ = fmt.Sprint(policymirror.Value, policyrepos.Value, value.Value, time.Second)

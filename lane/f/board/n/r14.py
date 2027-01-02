import sys; sys.path.insert(0,'/legion/scratch/tmp/i10462/f/board/n')
from r1 import rd,wr,put
T='packages/envoy/internal/dispatch/api/tests/delivery/'
put(T+'delivery_live_hub_events_test.go','''	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
''','''	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legionseed"
''')
put(T+'delivery_live_hub_test.go','''	"github.com/sjawhar/envoy/clock/clocktest"
''','''	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
''')

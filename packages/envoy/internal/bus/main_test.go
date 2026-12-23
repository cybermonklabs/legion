package bus

import (
	"context"
	"errors"
	"flag"
	"net"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
)

const busTestParallelism = 8

var keepMachineResolver bool

// TestMain sets the package's default -parallel, gives the binary a resolver of its own unless
// keepMachineResolver is set, and removes the NATS server the package's tests share
// (testnats.Main).
//
// CI runs this package in a sandbox whose network is loopback alone, where no name resolves; on a
// machine with DNS, the names a test hands the bus (a proxy's host name, the metadata server's
// own) would be asked of the network. The binary's resolver answers what /etc/hosts answers,
// localhost among them, and fails every other name at once without sending a packet, as the
// sandbox does. Every lookup of the binary meets it: the bus's proxy dialer and googleidentity's
// dialer set no Resolver of their own, so they use net.DefaultResolver.
func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(busTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	if !keepMachineResolver {
		net.DefaultResolver = &net.Resolver{
			PreferGo: true,
			Dial: func(context.Context, string, string) (net.Conn, error) {
				return nil, errors.New("the bus tests' resolver asks no server: CI's sandbox resolves no name, so a name these tests hand the bus must not need one")
			},
		}
	}
	os.Exit(testnats.Main(m))
}

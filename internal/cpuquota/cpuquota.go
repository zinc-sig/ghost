// Package cpuquota pins GOMAXPROCS to the container's CPU quota so ghost's
// own runtime threads track the CPUs it may use rather than the host's core
// count.
package cpuquota

import (
	"math"

	"go.uber.org/automaxprocs/maxprocs"
)

// PinGOMAXPROCS sets GOMAXPROCS to max(ceil(quota), 2) when the container has
// a CPU quota, which can exceed the CPUs the process may use, and returns an
// error when the quota cannot be read; without a quota, or on an error,
// GOMAXPROCS is left at its default. A pre-set GOMAXPROCS environment
// variable takes precedence. GOMAXPROCS follows the quota because one P per
// host core makes a throttled container carry scheduler and timer work for
// cores it cannot use, which delays the agent's Temporal heartbeat, and the
// idle garbage-collection workers can occupy a thread per P, each charged to
// RLIMIT_NPROC alongside the student command. The runtime's own default,
// min(CPUs, max(ceil(quota), 2)), differs only when max(ceil(quota), 2)
// exceeds the CPUs the process may use; setting the value also stops the
// runtime from following a later change of the quota. logf, when not nil,
// receives one line describing the value chosen.
func PinGOMAXPROCS(logf func(format string, args ...any)) error {
	opts := []maxprocs.Option{
		maxprocs.RoundQuotaFunc(func(q float64) int { return int(math.Ceil(q)) }),
		maxprocs.Min(2),
	}
	if logf != nil {
		opts = append(opts, maxprocs.Logger(logf))
	}
	_, err := maxprocs.Set(opts...)
	return err
}

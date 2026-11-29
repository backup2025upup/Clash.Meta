//go:build (386 || amd64 || arm64 || arm64be) && !ios

package executor

import "math"

const concurrentCount = math.MaxInt

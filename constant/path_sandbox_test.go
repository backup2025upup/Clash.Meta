package constant

import (
	"testing"

	"github.com/metacubex/mihomo/constant/features"

	"github.com/stretchr/testify/assert"
)

func TestSandboxedPlatformsAllowAnyPath(t *testing.T) {
	if !features.Android && !sandboxedIOS {
		t.Skip("paths are confined only where no app sandbox does it")
	}
	assert.True(t, (&path{homeDir: "/var/mobile/home"}).IsSafePath("/private/var/mobile/elsewhere/key.pem"))
}

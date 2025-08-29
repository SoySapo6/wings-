package proot

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/pterodactyl/wings/environment"
)

func TestNew(t *testing.T) {
	m := &Metadata{RootFS: "/tmp"}
	c := &environment.Configuration{}
	e, err := New("test", m, c)

	assert.NoError(t, err)
	assert.Equal(t, "test", e.Id)
	assert.Equal(t, m, e.meta)
	assert.Equal(t, c, e.Configuration)
	assert.Equal(t, environment.ProcessOfflineState, e.State())
}

// TODO: Add more tests for the other methods.
// It is a bit complex to test the other methods because they require a running
// process and access to the /proc filesystem. We would need to mock the exec.Cmd
// and the proot command.

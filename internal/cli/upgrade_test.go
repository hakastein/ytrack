package cli_test

import (
	"testing"

	"github.com/hakastein/go-youtrack/fake"
	"github.com/stretchr/testify/assert"
)

func TestUpgradeRefusesABinaryWithoutAVersion(t *testing.T) {
	t.Parallel()

	got := runWith(t, envOf(fake.ServeNothing(t)), "upgrade")

	assert.Equal(t, faultDocument{code: "bad_usage", details: []detail{{key: "version", value: nil}}}, requireFault(t, got))
}

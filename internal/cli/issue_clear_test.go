package cli_test

import (
	"net/http"
	"testing"

	"github.com/hakastein/go-youtrack/fake"
	"github.com/stretchr/testify/assert"
)

func TestIssueUpdateEmptiesTheDescriptionUnderClear(t *testing.T) {
	t.Parallel()
	optional := writableField{id: "180-1", name: "Optional", valueType: "enum", canBeEmpty: true}
	read := issueToUpdate("DEV-1", projectResponse(optional),
		currentField{kind: "SingleEnumIssueCustomField", field: optional})
	held := receivedFields(receivedField{name: "Optional", valueType: "enum", binding: "180-1"})
	server := updating(t, fake.JSON(http.StatusOK, read),
		fake.JSON(http.StatusOK, createdIssueWith("DEV-1", "x", "null", held)))

	got := runWith(t, envOf(server), "issue", "update", "DEV-1", "--clear", "Description", "--fields", "idReadable")

	assert.Equal(t, outcome{stdout: "idReadable: \"DEV-1\"\n"}, got)
	sent := server.Last(t)
	assert.Equal(t, http.MethodPost, sent.Method)
	assert.Equal(t, "/api/issues/DEV-1", sent.URL.Path)
}

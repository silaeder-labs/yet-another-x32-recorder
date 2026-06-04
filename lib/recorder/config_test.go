package recorder

import "testing"

func TestConfigValidateOutputExists(t *testing.T) {
	tests := []struct {
		name         string
		outputExists string
		wantErr      bool
	}{
		{name: "fail", outputExists: "fail"},
		{name: "overwrite", outputExists: "overwrite"},
		{name: "append", outputExists: "append"},
		{name: "empty", outputExists: "", wantErr: true},
		{name: "invalid", outputExists: "rename", wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config := DefaultConfig()
			config.OutputPath = "take.mkv"
			config.OutputExists = test.outputExists

			err := config.Validate()
			if (err != nil) != test.wantErr {
				t.Fatalf("Validate() error = %v; wantErr %v", err, test.wantErr)
			}
		})
	}
}

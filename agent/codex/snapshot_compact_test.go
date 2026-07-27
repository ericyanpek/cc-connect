package codex

import (
	"reflect"
	"testing"
)

func TestCompactAgentMessageSnapshots(t *testing.T) {
	tests := []struct {
		name string
		in   []string
		want []string
	}{
		{
			name: "nil input",
			in:   nil,
			want: nil,
		},
		{
			name: "single message",
			in:   []string{"已读 a"},
			want: []string{"已读 a"},
		},
		{
			name: "growing prefix chain collapses to latest",
			in: []string{
				"已读",
				"已读\n总体判断",
				"已读\n总体判断\n关键风险",
			},
			want: []string{"已读\n总体判断\n关键风险"},
		},
		{
			name: "exact duplicates collapse",
			in:   []string{"same", "same", "same"},
			want: []string{"same"},
		},
		{
			name: "shorter prefix after longer is dropped",
			in:   []string{"abc def", "abc"},
			want: []string{"abc def"},
		},
		{
			name: "blank messages are skipped",
			in:   []string{"  ", "hello", "\n\t", "hello world"},
			want: []string{"hello world"},
		},
		{
			name: "unrelated messages are all kept",
			in:   []string{"first answer", "totally different second answer"},
			want: []string{"first answer", "totally different second answer"},
		},
		{
			name: "two independent growth chains both kept as latest",
			in: []string{
				"chain one",
				"chain one extended",
				"brand new chain two",
				"brand new chain two extended",
			},
			want: []string{"chain one extended", "brand new chain two extended"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := compactAgentMessageSnapshots(tt.in)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("compactAgentMessageSnapshots(%#v) = %#v, want %#v", tt.in, got, tt.want)
			}
		})
	}
}

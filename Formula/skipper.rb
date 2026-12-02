class Skipper < Formula
  desc "Intent-first developer platform CLI for Docker and Kubernetes"
  homepage "https://github.com/sensi012/skipper"
  version "0.1.2"
  license "Apache-2.0"

  on_macos do
    if Hardware::CPU.arm?
      url "https://github.com/sensi012/skipper/releases/download/v0.1.2/skipper-darwin-arm64"
      sha256 "289adbb705de969443a18ffac77113bf8d2f1deeaf9160e1f7ea966a3378c0fb"
    else
      url "https://github.com/sensi012/skipper/releases/download/v0.1.2/skipper-darwin-amd64"
      sha256 "96749315776444571b331a419b9ebbbc1f68a24bff346bb857cd9a5144659043"
    end
  end

  on_linux do
    if Hardware::CPU.arm?
      url "https://github.com/sensi012/skipper/releases/download/v0.1.2/skipper-linux-arm64"
      sha256 "5eb1886d22bdd89a1179808ebf41d4c9bd094e9a8c31e1d191a79c8accdd32ce"
    elsif Hardware::CPU.intel?
      url "https://github.com/sensi012/skipper/releases/download/v0.1.2/skipper-linux-amd64"
      sha256 "4f531ea29a6e2cd0dff655a8a1ae7d7ad81eaed1a125616c9dffaee65b2f2997"
    end
  end

  def install
    binary = Dir["skipper-*"].first
    bin.install binary => "skipper"
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/skipper --version")
  end
end
